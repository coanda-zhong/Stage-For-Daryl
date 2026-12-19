//go:build windows

package parking

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
)

// TestJournalFormat reads a journal as every version so far has written
// it. A field renamed would decode with zeros and send windows to the
// corner of the desktop without any error.
func TestJournalFormat(t *testing.T) {
	const old = `[{"Handle":1311234,"HomeX":120,"HomeY":-40,"SpotX":5280,"SpotY":-40}]`
	path := filepath.Join(t.TempDir(), journalName)
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []entry{{Handle: 1311234, HomeX: 120, HomeY: -40, SpotX: 5280, SpotY: -40}}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// And it is written back the same way.
	data, _ := json.Marshal(want)
	if string(data) != old {
		t.Errorf("written as %s, want %s", data, old)
	}
}

func TestWriteJournalReplacesWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", journalName)
	first := []entry{{Handle: 1, HomeX: 10}}
	second := []entry{{Handle: 2, HomeX: 20}, {Handle: 3, HomeX: 30}}
	for _, es := range [][]entry{first, second} {
		if err := writeJournal(path, es); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readJournal(path)
	if err != nil || len(got) != 2 || got[1] != second[1] {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("the file written beside the journal is left over: %v", err)
	}
}

// TestRecoverKeepsBrokenJournal: a journal cut short by a crash is all
// that knows where its windows belong, so it must not be deleted.
func TestRecoverKeepsBrokenJournal(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	broken := []byte(`[{"Handle":1311234,"HomeX":12`)
	if err := os.WriteFile(s.journal, broken, 0o644); err != nil {
		t.Fatal(err)
	}
	s.Recover()
	kept, err := os.ReadFile(s.journal + ".bad")
	if err != nil || string(kept) != string(broken) {
		t.Fatalf("the broken journal was not kept: %q, %v", kept, err)
	}
}

func TestRecoverRemovesJournalItRead(t *testing.T) {
	s := New(t.TempDir())
	// No such window: nothing to move, and the journal is done with.
	if err := writeJournal(s.journal, []entry{{Handle: 0x7ffffff0}}); err != nil {
		t.Fatal(err)
	}
	s.Recover()
	if _, err := os.Stat(s.journal); !os.IsNotExist(err) {
		t.Errorf("journal still there: %v", err)
	}
}

// TestRecoverSendsParkedHome: the journal's own spot tells that a window
// still sits where it was parked — only that window goes home, and one a
// user has since moved back on their own stays where they put it. Getting
// either way round would strand a window or move a user's window.
func TestRecoverSendsParkedHome(t *testing.T) {
	// The windows answer on the thread that made them, which pumps no
	// messages: everything must stay on that thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	s := New(t.TempDir())
	home := winapi.Point{X: 100, Y: 100}
	still := hiddenWindow(t)
	defer destroyWindow(still)
	moved := hiddenWindow(t)
	defer destroyWindow(moved)
	// Where they were parked, far off the desktop. The first still sits
	// there; the second its app has since brought back onto the desktop,
	// where it was made, so the journal must leave it be.
	spot := winapi.Point{X: winapi.WindowRect(moved).Right + 5000, Y: 100}
	winapi.Move(still, spot.X, spot.Y)
	entries := []entry{
		{Handle: uint64(still), HomeX: home.X, HomeY: home.Y, SpotX: spot.X, SpotY: spot.Y},
		{Handle: uint64(moved), HomeX: home.X, HomeY: home.Y, SpotX: spot.X, SpotY: spot.Y},
	}
	if err := writeJournal(s.journal, entries); err != nil {
		t.Fatal(err)
	}
	before := winapi.WindowRect(moved)
	s.Recover()
	// land sends the move without waiting: give the window a moment to
	// take it before judging where it ended up.
	for i := 0; i < 50 && at(still).Left != home.X; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if r := at(still); r.Left != home.X || r.Top != home.Y {
		t.Errorf("window still parked stayed at %v, want %v", r, home)
	}
	if r := winapi.WindowRect(moved); r != before {
		t.Errorf("window moved back by its app was sent to %v, want left at %v", r, before)
	}
}

// TestSecondBrokenJournalDoesNotTakeTheFirst: an unreadable journal kept
// aside is all that knows where its windows belong; a second one must
// not take its place, or the first is lost with them.
func TestSecondBrokenJournalDoesNotTakeTheFirst(t *testing.T) {
	s := New(t.TempDir())
	first := []byte(`[{"Handle":1,"HomeX":10`)
	second := []byte(`[{"Handle":2,"HomeX":20`)
	if err := os.WriteFile(s.journal, first, 0o644); err != nil {
		t.Fatal(err)
	}
	s.Recover()
	if err := os.WriteFile(s.journal, second, 0o644); err != nil {
		t.Fatal(err)
	}
	s.Recover()
	kept, err := os.ReadFile(s.journal + ".bad")
	if err != nil || string(kept) != string(first) {
		t.Fatalf("the first broken journal was not kept: %q, %v", kept, err)
	}
	beside := s.journal + ".bad."
	matches, _ := filepath.Glob(beside + "*")
	if len(matches) == 0 {
		t.Error("the second broken journal was dropped")
	}
}

// TestClosedParksNothing: once quitting, nothing goes off the desktop and
// nothing is written to the journal.
func TestClosedParksNothing(t *testing.T) {
	// The window answers on the thread that made it, which pumps no
	// messages: everything must stay on that thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := hiddenWindow(t)
	defer destroyWindow(h)
	s := New(t.TempDir())
	if !s.Park(h) {
		t.Fatal("could not park the test's window at all")
	}
	s.Unpark(h)
	s.Close()
	if s.Park(h) {
		t.Error("parked a window after Close")
	}
	s.Rehome(h, winapi.Rect{Right: 100, Bottom: 100})
	if _, err := os.Stat(s.journal); !os.IsNotExist(err) {
		t.Errorf("journal written after Close: %v", err)
	}
}

// hiddenWindow creates a hidden window of the system's STATIC class on the
// primary display, which nobody sees. It dies only on the thread that made
// it, and a t.Cleanup runs after the test's deferred UnlockOSThread lets
// the goroutine wander: the caller destroys it with a defer, which runs
// first.
func hiddenWindow(t *testing.T) winapi.HWND {
	t.Helper()
	user32 := syscall.NewLazyDLL("user32.dll")
	create := user32.NewProc("CreateWindowExW")
	class, _ := syscall.UTF16PtrFromString("STATIC")
	const wsPopup = 0x80000000
	h, _, err := create.Call(0, uintptr(unsafe.Pointer(class)), 0, wsPopup, 100, 100, 200, 100, 0, 0, 0, 0)
	if h == 0 {
		t.Fatal("CreateWindowExW:", err)
	}
	return winapi.HWND(h)
}

// destroyWindow takes a window down on the thread that made it, where
// DestroyWindow works.
func destroyWindow(h winapi.HWND) {
	syscall.NewLazyDLL("user32.dll").NewProc("DestroyWindow").Call(uintptr(h))
}

func TestOnDesktopIn(t *testing.T) {
	mon := winapi.Monitor{
		Monitor: winapi.Rect{Left: 0, Top: 0, Right: 1920, Bottom: 1080},
		Work:    winapi.Rect{Left: 124, Top: 0, Right: 1920, Bottom: 1032},
		DPI:     96,
		Primary: true,
	}
	mons := []winapi.Monitor{mon}

	// Normal window flush with right edge (+7px invisible DWM border) stays untouched.
	flush := winapi.Rect{Left: 700, Top: 60, Right: 1927, Bottom: 980}
	if got := onDesktopIn(flush, mons, 101); got != flush {
		t.Fatalf("flush window moved to %+v, want %+v", got, flush)
	}

	// Window clipping past right edge (like after remote resolution change) is pulled
	// back near monitor center and stays strictly inside Work.
	clipped := winapi.Rect{Left: 600, Top: 10, Right: 2020, Bottom: 970}
	got1 := onDesktopIn(clipped, mons, 0x1001)
	if got1 == clipped {
		t.Fatalf("clipped right-edge window was not pulled back: %+v", got1)
	}
	if got1.Left < mon.Work.Left || got1.Right > mon.Work.Right || got1.Top < mon.Work.Top || got1.Bottom > mon.Work.Bottom {
		t.Fatalf("pulled-back window %+v outside work area %+v", got1, mon.Work)
	}
	cx := (got1.Left + got1.Right) / 2
	if cx < 960-80 || cx > 960+80 {
		t.Fatalf("pulled-back window center %d not near monitor center 960 (%+v)", cx, got1)
	}

	// Different windows receive staggered offsets so they do not stack identically.
	got2 := onDesktopIn(clipped, mons, 0x2002)
	if got1 == got2 {
		t.Fatalf("different window seeds landed on identical rect %+v", got1)
	}

	// Peer-aware staggering guarantees an easy-to-click clearance (>=76px X or
	// >=48px Y) from an existing sibling window near center (no overlap or tiny sliver).
	peer := winapi.Point{X: got1.Left, Y: got1.Top}
	gotAvoid := onDesktopInAvoiding(clipped, mons, 0x1001, []winapi.Point{peer})
	dx := gotAvoid.Left - peer.X
	if dx < 0 {
		dx = -dx
	}
	dy := gotAvoid.Top - peer.Y
	if dy < 0 {
		dy = -dy
	}
	if dx < 76 && dy < 48 {
		t.Fatalf("peer-aware placement %+v too close to peer %+v (dx=%d, dy=%d)", gotAvoid, peer, dx, dy)
	}
	if gotAvoid.Left < mon.Work.Left || gotAvoid.Right > mon.Work.Right || gotAvoid.Top < mon.Work.Top || gotAvoid.Bottom > mon.Work.Bottom {
		t.Fatalf("peer-aware placement %+v outside work area %+v", gotAvoid, mon.Work)
	}

	// Window straddling two connected monitors is left untouched.
	mon2 := winapi.Monitor{
		Monitor: winapi.Rect{Left: 1920, Top: 0, Right: 3840, Bottom: 1080},
		Work:    winapi.Rect{Left: 1920, Top: 0, Right: 3840, Bottom: 1032},
		DPI:     96,
	}
	straddle := winapi.Rect{Left: 1500, Top: 100, Right: 2400, Bottom: 900}
	if got := onDesktopIn(straddle, []winapi.Monitor{mon, mon2}, 0x3003); got != straddle {
		t.Fatalf("dual-monitor straddling window moved to %+v", got)
	}
}

func TestHideRestoreAndRecoverLayered(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := hiddenWindow(t)
	defer destroyWindow(h)

	origEx := winapi.ExStyle(h)
	st, ok := winapi.HideLayered(h)
	if !ok {
		t.Fatal("HideLayered failed on standard Win32 window")
	}
	if ex := winapi.ExStyle(h); ex&(winapi.WsExLayered|winapi.WsExTransparent) != winapi.WsExLayered|winapi.WsExTransparent {
		t.Fatalf("expected layered+transparent bits set, got %#x", ex)
	}
	winapi.RestoreLayered(h, st)
	if ex := winapi.ExStyle(h); ex != origEx {
		t.Fatalf("RestoreLayered left exstyle %#x, want %#x", ex, origEx)
	}

	// Simulate unexpected termination while hidden: RecoverLayered must restore it.
	if _, ok := winapi.HideLayered(h); !ok {
		t.Fatal("second HideLayered failed")
	}
	winapi.RecoverLayered(h)
	if ex := winapi.ExStyle(h); ex != origEx {
		t.Fatalf("RecoverLayered left exstyle %#x, want %#x", ex, origEx)
	}
}

func TestOversizedWindowClampedToWorkArea(t *testing.T) {
	// Simulate transitioning a large window from a high-res/175% super-screen
	// back onto a smaller 1680x1050 125% laptop monitor.
	mon := winapi.Monitor{
		Monitor: winapi.Rect{Left: 0, Top: 0, Right: 1680, Bottom: 1050},
		Work:    winapi.Rect{Left: 155, Top: 0, Right: 1680, Bottom: 990},
		DPI:     120,
		Primary: true,
	}
	oversized := winapi.Rect{Left: 576, Top: 79, Right: 576 + 1841, Bottom: 79 + 1323}
	got := onDesktopIn([]winapi.Monitor{mon}[0].Work, nil, 0)
	_ = got
	fitted := onDesktopIn(oversized, []winapi.Monitor{mon}, 0x5555)
	if fitted.W() > mon.Work.W() || fitted.H() > mon.Work.H() {
		t.Fatalf("oversized window %+v not clamped within work size (%dx%d)", fitted, mon.Work.W(), mon.Work.H())
	}
	if fitted.Left < mon.Work.Left || fitted.Right > mon.Work.Right || fitted.Top < mon.Work.Top || fitted.Bottom > mon.Work.Bottom {
		t.Fatalf("oversized window %+v outside work area %+v", fitted, mon.Work)
	}
	// Exact borderless fullscreen window matching mon.Monitor must remain untouched.
	if fs := onDesktopIn(mon.Monitor, []winapi.Monitor{mon}, 0x7777); fs != mon.Monitor {
		t.Fatalf("borderless fullscreen window moved to %+v, want %+v", fs, mon.Monitor)
	}
}

func TestNearSpot(t *testing.T) {
	spot := winapi.Point{X: 1840, Y: 1}
	if !nearSpot(winapi.Rect{Left: 1852, Top: -10, Right: 2500, Bottom: 900}, spot, 120) {
		t.Fatal("small DPI nudge near spot should be recognized")
	}
	if nearSpot(winapi.Rect{Left: 600, Top: 80, Right: 1400, Bottom: 800}, spot, 120) {
		t.Fatal("window far from spot should not match nearSpot")
	}
}

func TestAsyncJournalFlushCoalesces(t *testing.T) {
	s := New(t.TempDir())
	for i := 1; i <= 8; i++ {
		s.parked[winapi.HWND(i)] = parked{
			Home: winapi.Rect{Left: int32(i * 10), Top: 20, Right: int32(i*10 + 100), Bottom: 120},
			Spot: winapi.Point{X: 3000, Y: 20},
		}
		s.save()
	}
	s.Flush()
	got, err := readJournal(s.journal)
	if err != nil || len(got) != 8 {
		t.Fatalf("flushed journal len=%d err=%v, want 8 entries", len(got), err)
	}
	clear(s.parked)
	s.save()
	s.Flush()
	if _, err := os.Stat(s.journal); !os.IsNotExist(err) {
		t.Fatalf("journal should be removed after empty flush: %v", err)
	}
}
