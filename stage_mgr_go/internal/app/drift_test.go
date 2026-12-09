package app

import (
	"testing"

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
