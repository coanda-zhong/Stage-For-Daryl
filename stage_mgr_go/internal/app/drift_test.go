package app

import (
	"slices"
	"testing"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
)

func TestAppBarDriftTarget(t *testing.T) {
	work := winapi.Rect{Left: 200, Top: 0, Right: 1920, Bottom: 1032}

	// Exact +200px rightward drift when reopening an app with left Fixed AppBar.
	prev := winapi.Rect{Left: 400, Top: 120, Right: 1200, Bottom: 720}
	cur := prev.Offset(200, 0)
	to, ok := appBarDriftTarget(prev, cur, work, 200)
	if !ok || to.X != 400 || to.Y != 120 {
		t.Fatalf("exact drift = (%v, %v), want ({400 120}, true)", to, ok)
	}

	// Drift near the right edge gets clamped to work.Right - width.
	nearRight := winapi.Rect{Left: 1050, Top: 120, Right: 1850, Bottom: 720}
	clamped := winapi.Rect{Left: 1120, Top: 120, Right: 1920, Bottom: 720}
	to, ok = appBarDriftTarget(nearRight, clamped, work, 200)
	if !ok || to.X != 1050 || to.Y != 120 {
		t.Fatalf("clamped drift = (%v, %v), want ({1050 120}, true)", to, ok)
	}

	// Well-behaved app reopening at its saved position is untouched.
	if _, ok := appBarDriftTarget(prev, prev, work, 200); ok {
		t.Fatal("same position should not be treated as drift")
	}

	// Standard Windows cascade (+26, +26) is untouched.
	if _, ok := appBarDriftTarget(prev, prev.Offset(26, 26), work, 200); ok {
		t.Fatal("normal cascade should not be treated as drift")
	}

	// Different window size is untouched.
	resized := winapi.Rect{Left: 600, Top: 120, Right: 1500, Bottom: 720}
	if _, ok := appBarDriftTarget(prev, resized, work, 200); ok {
		t.Fatal("resized window should not be treated as drift")
	}

	// Floating mode or right-side sidebar has workShift == 0.
	if _, ok := appBarDriftTarget(prev, cur, work, 0); ok {
		t.Fatal("zero work shift should not trigger drift guard")
	}
}

func TestSnapshotDisplays(t *testing.T) {
	base := []winapi.Monitor{{
		Device:  `\\.\DISPLAY1`,
		Monitor: winapi.Rect{Left: 0, Top: 0, Right: 1680, Bottom: 1050},
		Work:    winapi.Rect{Left: 0, Top: 0, Right: 1680, Bottom: 1002},
		DPI:     120,
	}}
	workChanged := []winapi.Monitor{{
		Device:  `\\.\DISPLAY1`,
		Monitor: winapi.Rect{Left: 0, Top: 0, Right: 1680, Bottom: 1050},
		Work:    winapi.Rect{Left: 124, Top: 0, Right: 1680, Bottom: 1002},
		DPI:     120,
	}}
	dpiChanged := []winapi.Monitor{{
		Device:  `\\.\DISPLAY1`,
		Monitor: winapi.Rect{Left: 0, Top: 0, Right: 1680, Bottom: 1050},
		Work:    winapi.Rect{Left: 124, Top: 0, Right: 1680, Bottom: 1002},
		DPI:     168,
	}}
	s0 := snapshotDisplays(base)
	sWork := snapshotDisplays(workChanged)
	sDPI := snapshotDisplays(dpiChanged)
	if !slices.Equal(s0, sWork) {
		t.Fatalf("Work rect change (e.g. AppBar reservation) must not alter snapshot: %+v vs %+v", s0, sWork)
	}
	if slices.Equal(s0, sDPI) {
		t.Fatalf("DPI change must alter snapshot: %+v vs %+v", s0, sDPI)
	}
}

func TestShouldAutoFitNewWindow(t *testing.T) {
	t0 := time.Unix(1000, 0)
	if !shouldAutoFitNewWindow(time.Time{}, t0, false, false) {
		t.Fatal("unseen window should auto-fit")
	}
	if !shouldAutoFitNewWindow(t0, t0.Add(800*time.Millisecond), false, false) {
		t.Fatal("window within grace period should auto-fit")
	}
	if shouldAutoFitNewWindow(t0, t0.Add(3*time.Second), false, false) {
		t.Fatal("established window past grace period must not auto-fit")
	}
	if shouldAutoFitNewWindow(t0, t0.Add(200*time.Millisecond), true, false) {
		t.Fatal("user-dragged window must not auto-fit")
	}
	if shouldAutoFitNewWindow(t0, t0.Add(200*time.Millisecond), false, true) {
		t.Fatal("active drag must suppress auto-fit")
	}
}
