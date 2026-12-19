package app

import (
	"testing"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/parking"
	"github.com/e1roy/stage_manager_for_windows/internal/settings"
	"github.com/e1roy/stage_manager_for_windows/internal/stage"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
)

func TestMinimizeTargetOnlyTakesStagedGroup(t *testing.T) {
	var first, other stage.Display
	first.Init("editor", time.Now())
	first.Switch([]string{"editor", "terminal"}, time.Now())
	other.Init("browser", time.Now())
	a := &App{displays: []*display{{model: first}, {model: other}}}
	// Resolve from the cached window's app and display, before the catalog
	// removes the iconic HWND. A window on another stage is not this target.
	d := a.displays[0]
	if got := minimizeNext(d, "editor", true); got == nil || len(got) != 0 {
		t.Fatalf("group should leave stage = %v", got)
	}
	if got := minimizeNext(d, "absent", true); got != nil {
		t.Fatalf("unstaged app changed stage: %v", got)
	}
	if got := minimizeNext(a.displays[1], "browser", true); len(got) != 0 || got == nil {
		t.Fatalf("last app should clear stage: %v", got)
	}
}

func TestMinimizeBringsBackPreviousOnlyWhenEnabled(t *testing.T) {
	var m stage.Display
	m.Init("old", time.Now())
	m.Switch([]string{"editor"}, time.Now())
	d := &display{model: m}
	if got := minimizeNext(d, "editor", false); got == nil || len(got) != 0 {
		t.Fatalf("minimize with returnPrev=false should clear stage to desktop, got %v", got)
	}
	if got := minimizeNext(d, "editor", true); len(got) != 1 || got[0] != "old" {
		t.Fatalf("minimize with returnPrev=true should bring back the previous stage, got %v", got)
	}
}

func TestMinimizeLeftToWindowsKeepsItsAnimation(t *testing.T) {
	var m stage.Display
	m.Init("editor", time.Now())
	a := &App{displays: []*display{{mon: winapi.Monitor{Device: "on"}, model: m}}}
	a.settings.HideInactive = true
	if a.calmWanted(catalog.Window{App: "editor"}) {
		t.Fatal("with the window going to the taskbar, its minimize animation plays")
	}
}

func TestClearStagesSkipsEmptyAndDisabledAndDoesNotToggle(t *testing.T) {
	var filled, empty, disabled stage.Display
	filled.Init("editor", time.Now())
	disabled.Init("other", time.Now())
	a := &App{displays: []*display{{mon: winapi.Monitor{Device: "on"}, model: filled}, {mon: winapi.Monitor{Device: "empty"}, model: empty}, {mon: winapi.Monitor{Device: "off"}, model: disabled}}}
	a.settings.Displays = map[string]bool{"off": false}
	got := a.stagesToClear()
	if len(got) != 1 || got[0] != a.displays[0] {
		t.Fatalf("stages to clear = %v", got)
	}
	a.displays[0].model.Switch(nil, time.Now())
	if got = a.stagesToClear(); len(got) != 0 {
		t.Fatalf("second clear should remain empty: %v", got)
	}
}

func TestMinimizeWaitsForNativeIconicTransition(t *testing.T) {
	target := &minimizeTarget{}
	if restore, done := target.observe(false); restore || done {
		t.Fatal("do not switch before native minimize has happened")
	}
	if restore, done := target.observe(true); !restore || done {
		t.Fatal("iconic window must be restored before parking")
	}
	if restore, done := target.observe(false); restore || !done {
		t.Fatal("switch only after the asynchronous restore has completed")
	}
}

func TestClearStagesHonorsStageInFlight(t *testing.T) {
	var model stage.Display
	model.Init("old", time.Now())
	d := &display{mon: winapi.Monitor{Device: "on"}, model: model}
	a := &App{displays: []*display{d}, queued: map[*display]*switchRequest{}}
	a.running = &switchRequest{d: d, next: []string{"new"}}
	if got := a.stagesToClear(); len(got) != 1 || got[0] != d {
		t.Fatalf("incoming stage must be cleared: %v", got)
	}
	a.queued[d] = &switchRequest{d: d, next: nil}
	if got := a.stagesToClear(); len(got) != 0 {
		t.Fatalf("clear already queued must not toggle: %v", got)
	}
}

func TestDesktopShortcutsTakenWheneverDisplayManaged(t *testing.T) {
	a := &App{displays: []*display{{mon: winapi.Monitor{Device: "enabled"}}}}
	if !a.wantsWinDesktop() {
		t.Fatal("managed display should take Win+D/Win+M even when hideInactive is off")
	}
	a.settings.HideInactive = true
	if !a.wantsWinDesktop() {
		t.Fatal("managed stage should take shortcuts")
	}
	a.settings.Displays = map[string]bool{"enabled": false}
	if a.wantsWinDesktop() {
		t.Fatal("native shortcuts must work with no managed displays")
	}
	a.settings.Displays = nil
	a.quitting = true
	if a.wantsWinDesktop() {
		t.Fatal("native shortcuts must work after shutdown")
	}
}

func TestDesktopClickHookAndTriggerMode(t *testing.T) {
	a := &App{
		settings: settings.Default(),
		displays: []*display{{mon: winapi.Monitor{Device: "enabled"}}},
	}
	a.settings.HideInactive = false
	if !a.wantsDesktopClick() {
		t.Fatal("desktop click hook should stay active when hideInactive is off")
	}
	a.settings.ClickDesktopClears = false
	if a.wantsDesktopClick() {
		t.Fatal("desktop click hook should turn off with setting")
	}
	if !desktopClickMatches(settings.DesktopClickSingle, 1) || desktopClickMatches(settings.DesktopClickSingle, 2) {
		t.Fatal("single-click trigger mismatch")
	}
	if desktopClickMatches(settings.DesktopClickDouble, 1) || !desktopClickMatches(settings.DesktopClickDouble, 2) {
		t.Fatal("double-click trigger mismatch")
	}
}

func TestDesktopClickCounter(t *testing.T) {
	var c desktopClickCounter
	if got := c.count(winapi.Point{X: 100, Y: 100}, 1000, 500); got != 1 {
		t.Fatalf("first click = %d, want 1", got)
	}
	if got := c.count(winapi.Point{X: 104, Y: 102}, 1250, 500); got != 2 {
		t.Fatalf("second click = %d, want 2", got)
	}
	if got := c.count(winapi.Point{X: 104, Y: 102}, 1400, 500); got != 1 {
		t.Fatalf("third click = %d, want 1", got)
	}
	// Resetting (e.g. after an app click) prevents pairing into a double-click.
	c.reset()
	if got := c.count(winapi.Point{X: 104, Y: 102}, 1500, 500); got != 1 {
		t.Fatalf("click after reset = %d, want 1", got)
	}
}

func TestPointHitsVisibleWindow(t *testing.T) {
	d := &display{mon: winapi.Monitor{
		Device:  "m1",
		Monitor: winapi.Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1080},
		Work:    winapi.Rect{Left: 200, Top: 0, Right: 1920, Bottom: 1040},
	}}
	a := &App{
		park:     parking.New(t.TempDir()),
		displays: []*display{d},
		windows: []catalog.Window{
			{HWND: 1, Frame: winapi.Rect{Left: 300, Top: 100, Right: 1100, Bottom: 700}},
			{HWND: 2, Iconic: true, Frame: winapi.Rect{Left: 1200, Top: 100, Right: 1800, Bottom: 700}},
		},
	}
	if !a.pointHitsVisibleWindow(winapi.Point{X: 500, Y: 300}) {
		t.Fatal("point inside visible window should hit")
	}
	if a.pointHitsVisibleWindow(winapi.Point{X: 100, Y: 300}) {
		t.Fatal("point in blank strip band should not hit visible window")
	}
	if a.pointHitsVisibleWindow(winapi.Point{X: 1500, Y: 300}) {
		t.Fatal("point inside iconic window's restored rect should not hit")
	}
}

func TestRestoreSetForFallsBackWhenLastAppClosed(t *testing.T) {
	now := time.Now()
	var m stage.Display
	m.Init("appA", now)
	m.SeedRecent([]string{"appZero"})
	// User switches from appA -> appB, then clicks desktop to clear appB.
	m.Switch([]string{"appB"}, now)
	m.Switch(nil, now)

	d := &display{
		mon:   winapi.Monitor{Device: "m1"},
		model: m,
	}
	a := &App{settings: settings.Default(), displays: []*display{d}}
	groups := []*group{
		{app: "appB", name: "App B", windows: []catalog.Window{{HWND: 2, App: "appB"}}},
		{app: "appA", name: "App A", windows: []catalog.Window{{HWND: 1, App: "appA"}}},
		{app: "appZero", name: "App Zero", windows: []catalog.Window{{HWND: 3, App: "appZero"}}},
	}
	a.arrange(d, groups, now)

	// 1. Both open: empty-desktop click restores appB (the last open window).
	got := a.restoreSetFor(d)
	if got == nil || got.key != "appB" {
		t.Fatalf("expected appB before close, got %+v", got)
	}

	// 2. appB closes: empty-desktop click falls back to appA (opened before appB).
	a.arrange(d, groups[1:], now)
	got = a.restoreSetFor(d)
	if got == nil || got.key != "appA" {
		t.Fatalf("expected fallback to appA after appB closed, got %+v", got)
	}

	// 3. appA also closes: falls back to seeded appZero.
	a.arrange(d, groups[2:], now)
	got = a.restoreSetFor(d)
	if got == nil || got.key != "appZero" {
		t.Fatalf("expected fallback to appZero after appA closed, got %+v", got)
	}
}

func TestShouldJoinExplorer(t *testing.T) {
	now := time.Now()
	s := settings.Default()
	explorerWin := catalog.Window{HWND: 10, App: "explorer", Exe: `C:\Windows\explorer.exe`}
	d := &display{
		mon:     winapi.Monitor{Device: "m1"},
		onStage: []*group{{app: "explorer", name: "File Explorer", windows: []catalog.Window{explorerWin}}},
	}
	a := &App{
		settings: s,
		displays: []*display{d},
		seen: map[winapi.HWND]time.Time{
			20: now.Add(-30 * time.Second), // already-running app (e.g. Chrome or Photos)
		},
	}

	brandNewViewer := catalog.Window{HWND: 30, App: "photos", Exe: `C:\Program Files\Photos.exe`}
	if !a.shouldJoinExplorer(d, brandNewViewer, now) {
		t.Fatal("brand-new viewer opened while Explorer is on stage should join Explorer")
	}

	oldApp := catalog.Window{HWND: 20, App: "chrome", Exe: `C:\Program Files\Chrome.exe`}
	if a.shouldJoinExplorer(d, oldApp, now) {
		t.Fatal("existing app switched via Alt+Tab without Explorer double-click should not join Explorer")
	}

	// Single-instance viewer reused via double-click in Explorer (including slower
	// 3.2s Excel/video file launch).
	a.lastExplorerOpen = now.Add(-3200 * time.Millisecond)
	if !a.shouldJoinExplorer(d, oldApp, now) {
		t.Fatal("reused single-instance viewer after Explorer double-click should join Explorer")
	}

	// Explicit taskbar/tray click overrides recent Explorer double-click.
	a.lastTrayClick = now.Add(-200 * time.Millisecond)
	if a.shouldJoinExplorer(d, oldApp, now) {
		t.Fatal("taskbar/tray click must switch normally instead of joining Explorer")
	}
	a.lastTrayClick = time.Time{}

	// Another File Explorer window keeps normal Explorer grouping instead of self-joining.
	otherExplorer := catalog.Window{HWND: 40, App: "explorer#2", Exe: `C:\Windows\explorer.exe`}
	if a.shouldJoinExplorer(d, otherExplorer, now) {
		t.Fatal("another Explorer window should not trigger companion join")
	}

	// Turning off KeepExplorerOnOpen disables joining cleanly.
	a.settings.KeepExplorerOnOpen = false
	if a.shouldJoinExplorer(d, brandNewViewer, now) {
		t.Fatal("KeepExplorerOnOpen=false must disable joining")
	}
}
