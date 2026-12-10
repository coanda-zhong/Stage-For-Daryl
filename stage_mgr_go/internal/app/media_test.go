package app

import (
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
	"github.com/egoist/mygo/ui"
)

// TestCaptureAsksOnceAtATime: a window whose app does not answer holds the
// capture it is in, and one capture slot with it. Asked again with every
// switch away from it, it would take the slots one by one until no window
// could be captured at all.
func TestCaptureAsksOnceAtATime(t *testing.T) {
	m := newMedia()
	var calls atomic.Int32
	release := make(chan struct{})
	defer close(release)
	m.shoot = func(winapi.HWND, int) *image.RGBA {
		calls.Add(1)
		<-release
		return nil
	}
	const h = winapi.HWND(0x7ffffff0)
	for range cap(m.sem) + 1 {
		m.capture([]winapi.HWND{h}, false, time.Millisecond, nil)
	}
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("asked the window %d times, want once", n)
	}
	// Another window still gets a slot.
	m.capture([]winapi.HWND{h + 1}, false, time.Millisecond, nil)
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 2 {
		t.Fatalf("another window was not captured: %d calls", n)
	}
}

// TestForgetDropsPending: a window that closed while captured is not
// waited for any longer.
func TestForgetDropsPending(t *testing.T) {
	m := newMedia()
	m.pending[1] = true
	m.forget(map[winapi.HWND]bool{})
	if m.pending[1] {
		t.Error("a gone window is still counted as being captured")
	}
}

func TestEvictIdleFlightsAndPruneIcons(t *testing.T) {
	m := newMedia()
	cardBmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	flyBmp := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 64)))
	now := time.Now()
	m.stills[1] = &still{card: cardBmp, fly: flyBmp, flyBytes: 64 * 64 * 4, at: now.Add(-idleFlightTTL - time.Second)}
	m.stills[2] = &still{card: cardBmp, fly: flyBmp, flyBytes: 64 * 64 * 4, at: now.Add(-5 * time.Second)}
	m.flyBytes = 2 * 64 * 64 * 4
	m.lastReclaim = now // avoid spawning async GC during unit test

	freed := m.evictIdleFlights(now)
	if freed != 64*64*4 {
		t.Fatalf("freed %d bytes, want %d", freed, 64*64*4)
	}
	if m.stills[1].fly != cardBmp || !m.stills[1].flyDirty || m.stills[1].flyBytes != 0 {
		t.Fatalf("idle still 1 not evicted cleanly: %+v", m.stills[1])
	}
	if m.stills[2].fly != flyBmp || m.stills[2].flyDirty {
		t.Fatalf("recent still 2 should stay cached: %+v", m.stills[2])
	}
	if m.flyBytes != 64*64*4 {
		t.Fatalf("flyBytes = %d, want %d", m.flyBytes, 64*64*4)
	}

	w1 := catalog.Window{HWND: 1, Program: "app1"}
	w2 := catalog.Window{HWND: 2, Program: "app2"}
	m.icons[iconKey(w1)] = cardBmp
	m.icons[iconKey(w2)] = cardBmp
	m.pruneIcons([]catalog.Window{w1})
	if len(m.icons) != 1 || m.icons[iconKey(w1)] == nil {
		t.Fatalf("pruneIcons left %d entries", len(m.icons))
	}
}
