package app

import (
	"image"
	"slices"
	"testing"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/settings"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
	"github.com/egoist/mygo/ui"
)

type request struct {
	act action
	app string
}

// testStrip builds a strip of two apps whose cards report what they ask
// for, without any window or the system behind them.
func testStrip(t *testing.T) (*strip, *[]request, *ui.Tester) {
	t.Helper()
	var got []request
	a := &App{settings: settings.Default(), media: newMedia(), ready: true}
	a.act = func(act action, _ *display, s *set) { got = append(got, request{act, s.key}) }
	d := newDisplay(winapi.Monitor{})
	d.mon.Work = winapi.Rect{Right: 2000, Bottom: 900}
	for i, app := range []string{"mail", "notes"} {
		w := catalog.Window{HWND: winapi.HWND(i + 1), Title: app, App: app, Frame: winapi.Rect{Right: 1600, Bottom: 1000}}
		d.sets = append(d.sets, newSet([]*group{{app: app, name: app, windows: []catalog.Window{w}, z: i}}))
	}
	s := &strip{a: a, d: d, shown: true, scale: 1, rect: winapi.Rect{Right: 200, Bottom: 900}}
	d.strip = s
	tt := ui.NewTester(s.view, 200, 900)
	tt.Frame()
	return s, &got, tt
}

func center(r ui.Rect) (float32, float32) { return r.X + r.W/2, r.Y + r.H/2 }

func TestClickPicksCard(t *testing.T) {
	s, got, tt := testStrip(t)
	x, y := center(s.d.layout.cards[1])
	tt.ClickAt(x, y)
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actPick, "notes"}) {
		t.Fatalf("requests %v", *got)
	}
	if s.dragging {
		t.Fatal("a click left the strip dragging")
	}
}

func TestDragOutJoinsStage(t *testing.T) {
	s, got, tt := testStrip(t)
	x, y := center(s.d.layout.cards[0])
	tt.Move(x, y)
	tt.Frame()
	tt.Press(x, y)
	tt.Frame()
	for i := 1; i <= 10; i++ {
		tt.Move(x+float32(i)*25, y)
		tt.Frame()
	}
	if !s.dragging {
		t.Fatal("not dragging after the pointer moved")
	}
	tt.Release(x+250, y)
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actJoin, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
	if s.dragging {
		t.Fatal("still dragging after release")
	}
}

// From a strip on the right, the stage is leftward: a card dragged that
// way joins it, one dragged as far the other way does not.
func TestRightStripDragsLeftToStage(t *testing.T) {
	drag := func(dx float32) []request {
		s, got, tt := testStrip(t)
		s.a.settings.Sides = map[string]settings.Side{s.d.mon.Device: settings.Right}
		tt.Frame()
		x, y := center(s.d.layout.cards[0])
		if x < 100 {
			t.Fatalf("a card of a strip on the right at %v", x)
		}
		tt.Move(x, y)
		tt.Frame()
		tt.Press(x, y)
		tt.Frame()
		for i := 1; i <= 10; i++ {
			tt.Move(x+float32(i)*dx/10, y)
			tt.Frame()
		}
		tt.Release(x+dx, y)
		tt.Frame()
		return *got
	}
	if got := drag(-250); len(got) != 1 || got[0] != (request{actJoin, "mail"}) {
		t.Fatalf("dragged toward the stage: requests %v", got)
	}
	if got := drag(250); len(got) != 0 {
		t.Fatalf("dragged away from the stage: requests %v", got)
	}
}

func TestShortDragReturnsWithoutClick(t *testing.T) {
	s, got, tt := testStrip(t)
	x, y := center(s.d.layout.cards[0])
	tt.Move(x, y)
	tt.Frame()
	tt.Press(x, y)
	tt.Frame()
	for i := 1; i <= 4; i++ {
		tt.Move(x, y+float32(i)*10)
		tt.Frame()
	}
	tt.Release(x, y+40)
	tt.Frame()
	tt.Advance(time.Second)
	if len(*got) != 0 {
		t.Fatalf("a drag that went nowhere asked for %v", *got)
	}
}

func TestContextMenu(t *testing.T) {
	s, got, tt := testStrip(t)
	x, y := center(s.d.layout.cards[0])
	tt.RightClickAt(x, y)
	tt.Frame()
	if m := tt.Menu(); len(m) == 0 || m[0] != s.a.tr().PickStage {
		t.Fatalf("menu %v", m)
	}
	if err := tt.ChooseMenuItem(s.a.tr().CloseWindow); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actClose, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
}

func TestHiddenStripHasNoHits(t *testing.T) {
	s, _, tt := testStrip(t)
	if len(s.hits) != 2 {
		t.Fatalf("hits %v", s.hits)
	}
	s.shown = false
	tt.Frame()
	if len(s.hits) != 0 {
		t.Fatalf("a hidden strip keeps hits %v", s.hits)
	}
	if s.footerHit.W != 0 {
		t.Fatalf("a hidden strip keeps its footer %v", s.footerHit)
	}
}

// A floating strip sliding out is away, for its window to hide, only once
// it has stopped, and in a frame that asks for no other: sooner, the frame
// left waiting would start the next slide in late and end it at once.
func TestStripAwayOnceStopped(t *testing.T) {
	s, _, tt := testStrip(t)
	s.shown = false
	tt.Frame()
	for at := time.Duration(0); at < 3*time.Second; at += 10 * time.Millisecond {
		if s.away {
			if tt.FramePending() {
				t.Fatalf("away at %v with a frame to come", at)
			}
			return
		}
		tt.Advance(10 * time.Millisecond)
	}
	t.Fatal("never away")
}

// The band at the bottom of the strip takes the pointer, to bring up the
// overview's button, and a click there opens the overview. While the
// overview shows, the band is gone.
func TestFooterOpensOverview(t *testing.T) {
	s, _, tt := testStrip(t)
	var got []action
	s.a.act = func(act action, d *display, _ *set) {
		if d != s.d {
			t.Errorf("asked for display %p, not %p", d, s.d)
		}
		got = append(got, act)
	}
	x, y := center(footerButton(200, 900, s.a.panel(), false))
	if !s.over(winapi.Point{X: int32(x), Y: int32(y)}) {
		t.Fatalf("the strip lets the pointer through at its footer %v", s.footerHit)
	}
	if s.over(winapi.Point{X: int32(x), Y: int32(s.footerHit.Y - 10)}) {
		t.Fatal("the strip takes the pointer above its footer, where no card is")
	}
	// A narrow panel leaves the bottom beside it to the desktop.
	s.a.settings.PanelWidth = 0.3
	tt.Frame()
	if s.over(winapi.Point{X: stripPadLeft + 4, Y: int32(y)}) {
		t.Fatalf("the strip takes the pointer beside a narrow panel, in %v", s.footerHit)
	}
	s.a.settings.PanelWidth = 1
	tt.Frame()
	tt.Move(x, y)
	tt.Frame()
	tt.ClickAt(x, y)
	tt.Frame()
	if len(got) != 1 || got[0] != actOverview {
		t.Fatalf("requests %v", got)
	}
	s.d.inOverview = true
	tt.Frame()
	if s.footerHit.W != 0 {
		t.Fatalf("the footer stays %v while the overview shows", s.footerHit)
	}
}

func TestShiftClickJoinsStage(t *testing.T) {
	s, got, tt := testStrip(t)
	s.d.model.Init("code", time.Now())
	x, y := center(s.d.layout.cards[1])
	tt.ClickAtWith(ui.Shift, x, y)
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actJoin, "notes"}) {
		t.Fatalf("requests %v", *got)
	}
}

func TestSetCardSplits(t *testing.T) {
	s, got, tt := testStrip(t)
	s.d.sets = []*set{newSet([]*group{s.d.sets[0].apps[0], s.d.sets[1].apps[0]})}
	tt.Frame()
	// The card slides to its new place first.
	tt.Advance(time.Second)
	tt.Frame()
	if len(s.d.layout.cards) != 1 {
		t.Fatalf("%d cards for one set", len(s.d.layout.cards))
	}
	x, y := center(s.d.layout.cards[0])
	tt.RightClickAt(x, y)
	tt.Frame()
	if err := tt.ChooseMenuItem(s.a.tr().SplitSet); err != nil {
		t.Fatalf("%v; menu %v", err, tt.Menu())
	}
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actSplit, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
}

// The stage's own card, of two apps, splits too; the card menu no longer
// picks companions, which the settings do.
func TestStagedCardSplits(t *testing.T) {
	s, got, tt := testStrip(t)
	s.d.sets = []*set{newSet([]*group{s.d.sets[0].apps[0], s.d.sets[1].apps[0]})}
	s.d.sets[0].staged = true
	s.d.sets[0].windows[0].Exe = `C:\Tools\mail.exe`
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	x, y := center(s.d.layout.cards[0])
	tt.RightClickAt(x, y)
	tt.Frame()
	if err := tt.ChooseMenuItem(s.a.tr().CompanionLabel); err == nil {
		t.Fatal("the card menu picks companions")
	}
	tt.RightClickAt(x, y)
	tt.Frame()
	if err := tt.ChooseMenuItem(s.a.tr().SplitSet); err != nil {
		t.Fatalf("%v; menu %v", err, tt.Menu())
	}
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actSplit, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
}

// Dragged down past the next card, a card takes its place.
func TestDragDownReorders(t *testing.T) {
	s, got, tt := testStrip(t)
	x, y := center(s.d.layout.cards[0])
	step := s.d.layout.extent / 10
	tt.Move(x, y)
	tt.Frame()
	tt.Press(x, y)
	tt.Frame()
	for i := 1; i <= 10; i++ {
		tt.Move(x, y+float32(i)*step)
		tt.Frame()
	}
	if c := s.a.cardDrag; c == nil || c.aim != aimSort || c.at != 1 {
		t.Fatalf("dragged %+v", c)
	}
	tt.Release(x, y+10*step)
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actReorder, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
}

// The strip makes room for a card coming in from another display's strip,
// and around one of its own dragged up or down, which is drawn last.
func TestRoomForDraggedCard(t *testing.T) {
	s, _, _ := testStrip(t)
	other := &display{}
	s.a.cardDrag = &cardDrag{from: other, key: "music", aim: aimMove, to: s.d, at: 1}
	if slots, n, order := s.room(); !slices.Equal(slots, []int{0, 2}) || n != 3 || !slices.Equal(order, []int{0, 1}) {
		t.Fatalf("coming in: slots %v of %d, order %v", slots, n, order)
	}
	s.a.cardDrag = &cardDrag{from: s.d, key: "mail", aim: aimSort, to: s.d, at: 1}
	if slots, n, order := s.room(); !slices.Equal(slots, []int{0, 0}) || n != 2 || !slices.Equal(order, []int{1, 0}) {
		t.Fatalf("held: slots %v of %d, order %v", slots, n, order)
	}
	// Let go, it takes the slot it was dragged to till the strip has it.
	s.a.cardDrag.done = true
	if slots, _, order := s.room(); !slices.Equal(slots, []int{1, 0}) || !slices.Equal(order, []int{0, 1}) {
		t.Fatalf("let go: slots %v, order %v", slots, order)
	}
}

// The card of the stage last left is marked, whichever way the stage
// changed, and none is with the setting off.
func TestMarksPreviousStage(t *testing.T) {
	s, _, tt := testStrip(t)
	if s.previous != "" {
		t.Fatalf("%q marked before any switch", s.previous)
	}
	now := time.Now()
	s.d.model.Strip([]string{"mail", "notes", "code"})
	s.d.model.Switch([]string{"code"}, now)
	s.d.model.Switch([]string{"notes"}, now)
	tt.Frame()
	if s.previous != "code" {
		t.Fatalf("marked %q, want code", s.previous)
	}
	s.d.model.Switch([]string{"mail"}, now)
	tt.Frame()
	if s.previous != "notes" {
		t.Fatalf("marked %q, want notes", s.previous)
	}
	s.a.settings.MarkPrevious = false
	tt.Frame()
	if s.previous != "" {
		t.Fatalf("marked %q with the setting off", s.previous)
	}
}

// While ShowCloseButton is off (the default), hovering a card shows no close
// button; when on, a button at its front window's top right turns red under
// the pointer and closes the card's windows, rather than the card taking the
// click.
func TestCardCloseButton(t *testing.T) {
	s, got, tt := testStrip(t)
	tt.Move(center(s.d.layout.cards[0]))
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if _, ok := tt.Find(s.a.tr().CloseWindow); ok {
		t.Fatal("close button showed while ShowCloseButton is off")
	}
	s.a.settings.ShowCloseButton = true
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.Find(s.a.tr().CloseWindow); ok {
		t.Fatal("close button showed before hover delay elapsed")
	}
	tt.Advance(time.Second)
	tt.Frame()
	r, ok := tt.Find(s.a.tr().CloseWindow)
	if !ok {
		t.Fatalf("no close button on the hovered card: %q", tt.Texts())
	}
	x, y := center(r)
	tt.Move(x, y)
	tt.Advance(time.Second)
	if c := tt.Image().RGBAAt(int(x+r.W/4), int(y)); c.R < 150 || c.G > 100 {
		t.Fatalf("close button under the pointer is %v, not red", c)
	}
	tt.ClickAt(x, y)
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actClose, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
}

// A window with a card of its own goes by its title, and its card's menu
// keeps the windows of its app together again.
func TestSplitWindowCard(t *testing.T) {
	s, got, tt := testStrip(t)
	g := s.d.sets[0].apps[0]
	for _, ws := range [][]catalog.Window{g.windows, s.d.sets[0].windows} {
		ws[0].Exe, ws[0].Program, ws[0].Title = `C:\Tools\mail.exe`, `C:\TOOLS\MAIL.EXE`, "Inbox"
		ws[0].App = catalog.Unit(ws[0].Program, ws[0].HWND)
	}
	if title := s.d.sets[0].title(); title != "Inbox" {
		t.Fatalf("title %q", title)
	}
	x, y := center(s.d.layout.cards[0])
	tt.RightClickAt(x, y)
	tt.Frame()
	if err := tt.ChooseMenuItem(s.a.tr().KeepTogetherLabel); err == nil {
		t.Fatal("the menu keeps windows together while they are not split")
	}
	s.a.settings.SplitWindows = true
	tt.RightClickAt(x, y)
	tt.Frame()
	if err := tt.ChooseMenuItem(s.a.tr().KeepTogetherLabel); err != nil {
		t.Fatalf("%v; menu %v", err, tt.Menu())
	}
	tt.Frame()
	if len(*got) != 1 || (*got)[0] != (request{actKeepTogether, "mail"}) {
		t.Fatalf("requests %v", *got)
	}
}

// A flashing background window draws a subtle coral-red dot on its card's app
// icon, pulses briefly for flashPulseDuration, and then settles with zero idle
// frames requested; turning FlashBadge off or clearing the flash removes it.
func TestCardFlashBadge(t *testing.T) {
	s, _, tt := testStrip(t)
	g := s.d.sets[0]
	w := g.apps[0].front()
	s.a.media.icons[iconKey(w)] = ui.NewBitmap(image.NewNRGBA(image.Rect(0, 0, 32, 32)))
	s.a.flashing = map[winapi.HWND]time.Time{w.HWND: tt.Now()}
	tt.Frame()
	if !tt.FramePending() {
		t.Fatal("alert badge did not animate during initial pulse window")
	}
	tt.Advance(flashPulseDuration + 200*time.Millisecond)
	tt.Frame()
	if tt.FramePending() {
		t.Fatal("alert badge kept requesting frames after settling into static dot")
	}
	box := s.d.layout.cards[0]
	local := ui.Rect{W: box.W, H: box.H}
	row := iconRow(g.stack(local, false)[0], local, 1, float32(s.a.settings.IconScale), false)
	ir := row[0]
	dot := min(max(ir.W*0.48, 9), 19)
	cx := int(box.X + ir.X + ir.W - dot*0.15)
	cy := int(box.Y + ir.Y + dot*0.15)
	c := tt.Image().RGBAAt(cx, cy)
	if c.R < 200 || c.G > 110 || c.B > 110 {
		t.Fatalf("expected coral-red alert dot at (%d,%d), got %v", cx, cy, c)
	}
	s.a.settings.FlashBadge = false
	tt.Frame()
	c2 := tt.Image().RGBAAt(cx, cy)
	if c2.R > 200 && c2.G < 110 && c2.B < 110 {
		t.Fatalf("alert dot still visible at (%d,%d) after FlashBadge turned off: %v", cx, cy, c2)
	}
}

// Resting cards in compact fixed mode clamp their hover/hit bounds to their
// visible tilted silhouette within the reserved band, so adjacent desktop
// icons never wake a card prematurely; actually hovering the card expands the
// hit bounds to follow the unfolded card, then shrinks back on exit.
func TestDynamicCardHitRect(t *testing.T) {
	s, _, tt := testStrip(t)
	s.a.settings.StripMargin = settings.MarginCompact
	tt.Frame()
	reserveW := float32(200 * settings.MarginCompact.ReserveShare())
	restHit := s.hits[0]
	if restHit.X+restHit.W > reserveW+0.5 {
		t.Fatalf("resting compact card hit %+v spilled past reserveW %v", restHit, reserveW)
	}
	// Pointing just outside the reserved area (where a desktop icon sits)
	// must NOT wake the card or trigger s.over().
	iconX, iconY := reserveW+8, restHit.Y+restHit.H/2
	if s.over(winapi.Point{X: int32(iconX), Y: int32(iconY)}) {
		t.Fatalf("s.over returned true at desktop icon (%v,%v) for resting hit %+v", iconX, iconY, restHit)
	}
	tt.Move(iconX, iconY)
	tt.Frame()
	if s.d.card("mail").over {
		t.Fatal("pointing over adjacent desktop icon woke the resting card")
	}
	// Moving onto the visible card body wakes it and dynamically expands the hit rect.
	cx, cy := restHit.X+restHit.W/2, restHit.Y+restHit.H/2
	tt.Move(cx, cy)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if !s.d.card("mail").over {
		t.Fatal("moving onto visible card body did not wake it")
	}
	hoverHit := s.hits[0]
	if hoverHit.W <= restHit.W+5 {
		t.Fatalf("hovered hit %+v did not expand beyond resting hit %+v", hoverHit, restHit)
	}
	// Leaving the card shrinks its hit rect back within reserveW.
	tt.Move(195, 10)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if s.d.card("mail").over {
		t.Fatal("card stayed hovered after pointer left")
	}
	if afterHit := s.hits[0]; afterHit.X+afterHit.W > reserveW+0.5 {
		t.Fatalf("hit %+v did not shrink back inside reserveW %v after exit", afterHit, reserveW)
	}
	// The bottom overview panel must also stay strictly inside reserveW so it
	// never covers a maximized window's bottom-left corner.
	if s.footerHit.X+s.footerHit.W > reserveW+0.5 {
		t.Fatalf("compact footerHit %+v spilled past reserveW %v", s.footerHit, reserveW)
	}
}

func TestStripWantShown(t *testing.T) {
	s, _, _ := testStrip(t)
	now := time.Unix(1000, 0)

	// Fixed without FixedAutoHide stays shown even when covered.
	s.a.settings.Mode = settings.Fixed
	s.a.settings.FixedAutoHide = false
	s.d.covered = true
	if !s.wantShown(now) {
		t.Fatal("Fixed without FixedAutoHide should always stay shown")
	}

	// Fixed with FixedAutoHide shows when uncovered (even with 0 waiting cards)
	// and hides when covered unless revealed via edge, holdUntil, or dragging.
	s.a.settings.FixedAutoHide = true
	s.d.covered = false
	savedSets := s.d.sets
	s.d.sets = nil
	if !s.wantShown(now) {
		t.Fatal("FixedAutoHide uncovered strip should show even with 0 waiting cards")
	}
	s.d.sets = savedSets
	s.d.covered = true
	if s.wantShown(now) {
		t.Fatal("FixedAutoHide covered strip should hide when idle")
	}
	s.lastInside = now.Add(-100 * time.Millisecond)
	if !s.wantShown(now) {
		t.Fatal("FixedAutoHide strip should reveal while pointer is at edge/inside")
	}
	s.lastInside = time.Time{}
	s.holdUntil = now.Add(time.Second)
	if !s.wantShown(now) {
		t.Fatal("FixedAutoHide strip should reveal during holdUntil")
	}
	s.holdUntil = time.Time{}
	s.dragging = true
	if !s.wantShown(now) {
		t.Fatal("FixedAutoHide strip should reveal while dragging")
	}
	s.dragging = false

	// Floating without FloatingAutoHide shows when uncovered + waiting > 0 + ready.
	s.a.settings.Mode = settings.Floating
	s.a.settings.FloatingAutoHide = false
	s.d.covered = false
	if !s.wantShown(now) {
		t.Fatal("Floating without FloatingAutoHide should show when uncovered with waiting cards")
	}
	s.d.covered = true
	if s.wantShown(now) {
		t.Fatal("Floating without FloatingAutoHide should hide when covered")
	}
	s.d.covered = false
	s.d.sets = nil
	if s.wantShown(now) {
		t.Fatal("Floating without FloatingAutoHide should hide with 0 waiting cards")
	}
	s.d.sets = savedSets

	// Floating with FloatingAutoHide stays hidden even when uncovered and ready,
	// revealing only on edge hover / holdUntil / dragging.
	s.a.settings.FloatingAutoHide = true
	if s.wantShown(now) {
		t.Fatal("FloatingAutoHide should stay hidden when idle/uncovered")
	}
	s.lastInside = now.Add(-100 * time.Millisecond)
	if !s.wantShown(now) {
		t.Fatal("FloatingAutoHide should reveal on edge/inside")
	}
	s.lastInside = time.Time{}
	s.holdUntil = now.Add(time.Second)
	if !s.wantShown(now) {
		t.Fatal("FloatingAutoHide should reveal during holdUntil")
	}
	s.holdUntil = time.Time{}
	s.dragging = true
	if !s.wantShown(now) {
		t.Fatal("FloatingAutoHide should reveal while dragging")
	}
}

func TestFixedCoverBandAndCoversStripBand(t *testing.T) {
	s, _, _ := testStrip(t)
	s.a.settings.Mode = settings.Fixed
	s.reserveRect = winapi.Rect{Left: 0, Top: 0, Right: 124, Bottom: 900}

	// Left-side Fixed strip trims 4px off the stage-facing right edge of reserveRect.
	band := s.cardBand()
	if band.Left != 0 || band.Right != 120 {
		t.Fatalf("left fixed cardBand = %+v, want Left=0 Right=120", band)
	}

	// Right-side Fixed strip trims 4px off the stage-facing left edge.
	s.placed = true
	s.rect = winapi.Rect{Left: 1800, Top: 0, Right: 2000, Bottom: 900}
	s.reserveRect = winapi.Rect{Left: 1876, Top: 0, Right: 2000, Bottom: 900}
	bandR := s.cardBand()
	if bandR.Left != 1880 || bandR.Right != 2000 {
		t.Fatalf("right fixed cardBand = %+v, want Left=1880 Right=2000", bandR)
	}

	// Empty card list in Fixed mode still returns a band over reserveRect so empty strips dodge dragged windows.
	s.placed = false
	s.rect = winapi.Rect{Left: 0, Top: 0, Right: 200, Bottom: 900}
	s.reserveRect = winapi.Rect{Left: 0, Top: 0, Right: 124, Bottom: 900}
	s.d.layout.cards = nil
	emptyBand := s.cardBand()
	if emptyBand != (winapi.Rect{Left: 0, Top: 0, Right: 120, Bottom: 900}) {
		t.Fatalf("empty fixed cardBand = %+v, want {0 0 120 900}", emptyBand)
	}

	// coversStripBand behavior: zoomed windows ignored in Fixed mode, respected in Floating mode.
	snappedOrEdge := winapi.Rect{Left: 121, Top: 100, Right: 900, Bottom: 800}
	if coversStripBand(snappedOrEdge, band, true, false) {
		t.Fatal("window flush/1px outside reserveRect should not cover Fixed strip")
	}
	overlapping := winapi.Rect{Left: 80, Top: 200, Right: 900, Bottom: 800}
	if !coversStripBand(overlapping, band, true, false) {
		t.Fatal("non-zoomed overlapping window should cover Fixed strip")
	}
	if coversStripBand(overlapping, band, true, true) {
		t.Fatal("zoomed window should be ignored in Fixed mode")
	}
	if !coversStripBand(overlapping, band, false, true) {
		t.Fatal("zoomed overlapping window should cover Floating strip")
	}
}
