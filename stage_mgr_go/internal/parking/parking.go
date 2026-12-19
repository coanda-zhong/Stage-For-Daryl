//go:build windows

// Package parking hides windows by moving them just outside the desktop.
// Unlike minimizing, a parked window keeps its size and state and returns
// at once, without the app laying it out again. Every move is written to a
// journal, so that windows come back after Stage Manager ends unexpectedly.
package parking

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
)

// journalName is the file in the data directory that lists the parked
// windows and their homes, for Recover and Rescue.
const journalName = "parked-windows.json"

const (
	// gap keeps a parked window this far past the desktop's edge, so that
	// the shadow DWM draws around it does not show at the display's edge.
	gap = 160
	// No redraw: Windows does not paint windows off the desktop, so one
	// coming back would erase and repaint everything, and apps that paint
	// asynchronously would flash blank. Without it the window keeps the
	// picture it already had.
	moveFlags = winapi.SwpNoRedraw | winapi.SwpNoSize | winapi.SwpNoZOrder | winapi.SwpNoActivate |
		winapi.SwpNoOwnerZOrder | winapi.SwpAsyncWindowPos
	// A window coming home also works out its frame again. One that did so
	// while it waited, as Edge and other Chromium apps do now and then, found
	// no display there, and Chromium then makes the whole window its client
	// area: back on the desktop DWM sees a window without a frame and gives it
	// neither rounded corners nor a shadow, until it is resized. Asked here,
	// the app works it out for where the window is going.
	homeFlags = moveFlags | winapi.SwpFrameChanged
	// settle is how long a window just parked or lifted is left alone by
	// CollectEscaped: the move is sent off without waiting, and the app
	// may take a while to get to it.
	settle = time.Second
	// A window sent home that is not there after chaseAfter is sent again,
	// up to chaseTries times, and then fitted onto the nearest display.
	chaseAfter = 300 * time.Millisecond
	chaseTries = 3
)

type parked struct {
	Home       winapi.Rect  // the window rectangle it had on the desktop
	Spot       winapi.Point // where it waits
	Owner      winapi.HWND  // the window it went with, for a dialog
	At         time.Time
	Clamped    bool // app refused to leave the desktop and clamped its own edge
	Hidden     bool // hidden at DWM level (alpha=0 layered or 0x0 region fallback)
	Layered    bool // hidden via HideLayered (vs HideWindowRgn fallback)
	LayerState winapi.LayeredState
}

// Service parks and unparks windows. Use it from one goroutine.
type Service struct {
	parked   map[winapi.HWND]parked
	journal  string
	lifted   map[winapi.HWND]bool // parked windows home for a moment, see Lift
	homing   map[winapi.HWND]homing
	stubborn map[winapi.HWND]bool // windows known to clamp WM_WINDOWPOSCHANGING onto screen edge
	// closed is set once Stage Manager is quitting (Close): nothing may be
	// parked after the windows went home, or it would stay off the desktop.
	closed bool
	// Logf, when set, is told where windows go, for debug runs.
	Logf func(format string, args ...any)

	// saveMu serializes and coalesces disk journal writes (FlushFileBuffers)
	// off the UI main thread so slow disk flushes never stall Stage Manager
	// or trip the 5-second main-thread hang watchdog.
	saveMu         sync.Mutex
	pendingEntries []entry
	pendingDirty   bool
	writerRunning  bool
	flushCh        chan struct{}
}

func (s *Service) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// homing is a window sent home, until it gets there.
type homing struct {
	to    winapi.Point
	at    time.Time // when it was last sent
	tries int
}

// New keeps the journal in dir.
func New(dir string) *Service {
	return &Service{
		parked:   map[winapi.HWND]parked{},
		lifted:   map[winapi.HWND]bool{},
		homing:   map[winapi.HWND]homing{},
		stubborn: map[winapi.HWND]bool{},
		journal:  filepath.Join(dir, journalName),
	}
}

// Close makes the Service refuse to park or rehome any window from now on.
// Call it before RestoreAll as Stage Manager quits: a switch whose callback
// was already queued on the main thread could otherwise park a window
// after everything went home, with nobody left to bring it back.
func (s *Service) Close() {
	s.closed = true
	s.Flush()
}

// Flush blocks until any queued background journal write or removal finishes.
func (s *Service) Flush() {
	for {
		s.saveMu.Lock()
		if !s.writerRunning && !s.pendingDirty {
			s.saveMu.Unlock()
			return
		}
		ch := s.flushCh
		if ch == nil {
			ch = make(chan struct{})
			s.flushCh = ch
		}
		s.saveMu.Unlock()
		<-ch
	}
}

// IsParked reports whether a window is parked.
func (s *Service) IsParked(h winapi.HWND) bool { _, ok := s.parked[h]; return ok }

// IsClipped reports whether a parked window is currently hidden at the DWM
// layer (alpha=0 or 0x0 region) because its app refused to leave the screen.
func (s *Service) IsClipped(h winapi.HWND) bool { return s.parked[h].Hidden }

func (s *Service) hideStubborn(h winapi.HWND, p *parked) bool {
	if p.Hidden {
		return true
	}
	if st, ok := winapi.HideLayered(h); ok {
		p.Hidden, p.Layered, p.LayerState = true, true, st
		return true
	}
	if winapi.HideWindowRgn(h) {
		p.Hidden, p.Layered = true, false
		return true
	}
	return false
}

func (s *Service) unhideStubborn(h winapi.HWND, p *parked) {
	if !p.Hidden {
		return
	}
	if p.Layered {
		winapi.RestoreLayered(h, p.LayerState)
	} else {
		winapi.ResetWindowRgn(h)
	}
	p.Hidden, p.Layered = false, false
}

// Home returns where a parked window goes back to, recentered near its
// monitor's center (and staggered clear of sibling windows) if the stored
// position now overflows the screen.
func (s *Service) Home(h winapi.HWND) (winapi.Rect, bool) {
	p, ok := s.parked[h]
	if !ok {
		return winapi.Rect{}, false
	}
	return s.resolveHome(h, p.Home, nil), true
}

// FitCentered reports whether window h (currently at r) overflows its display
// and, if so, returns a position near the display's center with a slight
// per-window stagger, clamped cleanly inside the work area. Maximized windows
// and windows straddling two valid monitors are left untouched.
func FitCentered(h winapi.HWND, r winapi.Rect) (winapi.Rect, bool) {
	return FitCenteredAvoiding(h, r, nil)
}

// FitCenteredAvoiding is FitCentered while steering clear of sibling window
// top-left corners in peers so recovered windows remain visibly staggered and
// easy to click.
func FitCenteredAvoiding(h winapi.HWND, r winapi.Rect, peers []winapi.Point) (winapi.Rect, bool) {
	if r.Empty() || winapi.IsZoomed(h) {
		return r, false
	}
	next := onDesktopInAvoiding(r, winapi.Monitors(), uintptr(h), peers)
	return next, next != r
}

// FitWindowAsync moves window h to target and shrinks it to target dimensions
// when target is smaller than cur and h is a resizable thick-frame window.
func FitWindowAsync(h winapi.HWND, cur, target winapi.Rect) bool {
	if (target.W() < cur.W() || target.H() < cur.H()) && winapi.Style(h)&winapi.WsThickFrame != 0 {
		return winapi.MoveResizeAsync(h, target.Left, target.Top, target.W(), target.H())
	}
	return winapi.MoveAsync(h, target.Left, target.Top)
}

// Park moves a window, and the dialogs it owns, off the desktop.
func (s *Service) Park(h winapi.HWND) bool {
	if s.closed {
		s.logf("park %x %q refused: quitting", h, winapi.Title(h))
		return false
	}
	if s.IsParked(h) {
		return false
	}
	from := winapi.WindowRect(h)
	if !s.parkOne(h, 0, alone) {
		return false
	}
	// The windows it owns, the shadow some apps draw it in among them, wait
	// and come back where they are from it.
	root := s.parked[h]
	dx, dy := root.Spot.X-from.Left, root.Spot.Y-from.Top
	shiftX, shiftY := root.Home.Left-from.Left, root.Home.Top-from.Top
	along := func(r winapi.Rect) (winapi.Rect, winapi.Point) {
		if at := r.Offset(dx, dy); !winapi.OnAnyMonitor(at) {
			return r.Offset(shiftX, shiftY), winapi.Point{X: at.Left, Y: at.Top}
		}
		// Far enough from its owner to show there still, it waits apart.
		return alone(r)
	}
	for _, o := range catalog.OwnedWindows(h) {
		if !s.IsParked(o) {
			s.parkOne(o, h, along)
		}
	}
	// If this window previously clamped itself back onto the screen edge
	// (e.g. QQ Music), hide it and its parked owned windows immediately at
	// alpha=0 so there is zero visible flash on the right edge.
	if s.stubborn[h] {
		for w, q := range s.group(h) {
			if s.hideStubborn(w, &q) {
				s.parked[w] = q
			}
		}
	}
	s.save()
	return true
}

// Unpark brings windows and their parked dialogs home, above other
// windows, the first in front.
func (s *Service) Unpark(hs ...winapi.HWND) { s.UnparkUnder(0, hs...) }

// UnparkUnder is Unpark with a window to keep above the ones coming home:
// front, if it is not 0, is raised last in the same order, so that the
// windows it stays over do not come home on top of it. Raised apart, the
// two would race: the raise asked for first may land after the other.
func (s *Service) UnparkUnder(front winapi.HWND, hs ...winapi.HWND) {
	var home []winapi.HWND
	var placed []winapi.Point
	for _, h := range hs {
		if pt, ok := s.unparkAvoiding(h, placed); ok {
			home = append(home, h)
			placed = append(placed, pt)
		}
	}
	if len(home) == 0 {
		return
	}
	s.save()
	if front != 0 {
		home = append([]winapi.HWND{front}, home...)
	}
	raise(home)
}

func (s *Service) unpark(h winapi.HWND) bool {
	_, ok := s.unparkAvoiding(h, nil)
	return ok
}

func (s *Service) unparkAvoiding(h winapi.HWND, extraPeers []winapi.Point) (winapi.Point, bool) {
	root, ok := s.parked[h]
	if !ok {
		return winapi.Point{}, false
	}
	resolved := s.resolveHome(h, root.Home, extraPeers)
	homes := s.homesForResolved(h, root, resolved)
	resize := false
	if !winapi.IsIconic(h) && !winapi.IsZoomed(h) && winapi.Style(h)&winapi.WsThickFrame != 0 {
		if cur := winapi.WindowRect(h); !cur.Empty() && (resolved.W() < cur.W() || resolved.H() < cur.H()) {
			resize = true
		}
	}
	for w, p := range homes {
		if orig, ok := s.parked[w]; ok && orig.Hidden {
			s.unhideStubborn(w, &orig)
		}
		delete(s.parked, w)
		if w == h && resize {
			s.sendHomeRect(w, resolved)
		} else {
			s.sendHome(w, p)
		}
	}
	// A dialog opened while its owner was parked was placed next to the
	// parked window: bring it along by the same distance.
	home := homes[h]
	dx, dy := home.X-root.Spot.X, home.Y-root.Spot.Y
	for _, o := range catalog.OwnedWindows(h) {
		if r := winapi.WindowRect(o); winapi.MostlyOffscreen(r) {
			s.sendHome(o, reachable(r.Offset(dx, dy)))
		}
	}
	return home, true
}

// group yields a parked window and the parked dialogs that went with it.
func (s *Service) group(h winapi.HWND) iter.Seq2[winapi.HWND, parked] {
	return func(yield func(winapi.HWND, parked) bool) {
		for w, p := range s.parked {
			if (w == h || p.Owner == h) && !yield(w, p) {
				return
			}
		}
	}
}

// homes is where a parked window and its parked dialogs go back to: the
// window to its home, or the nearest place the displays show it whole, and
// its dialogs as far from it as they were, each kept reachable. Every way
// home (Unpark, Lift, RestoreAll) goes by it.
func (s *Service) homes(h winapi.HWND) map[winapi.HWND]winapi.Point {
	return s.homesAvoiding(h, nil)
}

func (s *Service) homesAvoiding(h winapi.HWND, extraPeers []winapi.Point) map[winapi.HWND]winapi.Point {
	root, ok := s.parked[h]
	if !ok {
		return nil
	}
	return s.homesForResolved(h, root, s.resolveHome(h, root.Home, extraPeers))
}

func (s *Service) homesForResolved(h winapi.HWND, root parked, home winapi.Rect) map[winapi.HWND]winapi.Point {
	dx, dy := home.Left-root.Home.Left, home.Top-root.Home.Top
	out := map[winapi.HWND]winapi.Point{}
	for w, p := range s.group(h) {
		if w == h {
			out[w] = winapi.Point{X: home.Left, Y: home.Top}
		} else {
			out[w] = reachable(p.Home.Offset(dx, dy))
		}
	}
	return out
}

// resolveHome returns home unchanged unless h overflows its display; when it
// does, it gathers sibling window positions (visible same-process windows plus
// other parked windows resolved in deterministic HWND order) so recovered
// multi-window apps stagger cleanly with wide clickable areas.
func (s *Service) resolveHome(h winapi.HWND, home winapi.Rect, extraPeers []winapi.Point) winapi.Rect {
	if h != 0 && winapi.IsZoomed(h) {
		return home
	}
	mons := winapi.Monitors()
	if len(mons) == 0 || home.Empty() {
		return home
	}
	mon, ok := targetMonitor(home, mons)
	if ok && !overflowsMonitors(home, mon, mons) {
		return home
	}
	peers := append([]winapi.Point(nil), extraPeers...)
	// Collect same-process visible on-stage sibling windows first.
	if pid, _ := winapi.ProcessID(h); pid != 0 {
		winapi.EnumWindows(func(o winapi.HWND) bool {
			if o == h || !winapi.IsWindowVisible(o) || winapi.IsIconic(o) || winapi.IsZoomed(o) {
				return true
			}
			if s.IsParked(o) {
				return true
			}
			if opid, _ := winapi.ProcessID(o); opid != pid {
				return true
			}
			r := winapi.WindowRect(o)
			if r.W() >= 120 && r.H() >= 80 && winapi.OnAnyMonitor(r) {
				peers = append(peers, winapi.Point{X: r.Left, Y: r.Top})
			}
			return true
		})
	}
	// Collect other parked root windows on the same display in deterministic
	// HWND order so paired overflowing windows (e.g. two Chrome windows) agree
	// between Home() (flight target) and Unpark() (landing target).
	var otherRoots []winapi.HWND
	for w, q := range s.parked {
		if w != h && q.Owner == 0 {
			otherRoots = append(otherRoots, w)
		}
	}
	slices.Sort(otherRoots)
	for _, w := range otherRoots {
		q := s.parked[w]
		qm, qok := targetMonitor(q.Home, mons)
		if qok && !overflowsMonitors(q.Home, qm, mons) {
			peers = append(peers, winapi.Point{X: q.Home.Left, Y: q.Home.Top})
		} else if w < h {
			resolved := onDesktopInAvoiding(q.Home, mons, uintptr(w), peers)
			peers = append(peers, winapi.Point{X: resolved.Left, Y: resolved.Top})
		}
	}
	return onDesktopInAvoiding(home, mons, uintptr(h), peers)
}

// reachable is where a window that comes along with another goes: where
// it was, unless no display shows any of it there. It is not fitted whole,
// as the shadow some apps draw a window in may reach past the display.
func reachable(r winapi.Rect) winapi.Point {
	if !winapi.OnAnyMonitor(r) {
		r = winapi.FitOnScreen(r)
	}
	return winapi.Point{X: r.Left, Y: r.Top}
}

// sendHome moves a window back onto the desktop and follows it until it
// gets there (Chase).
func (s *Service) sendHome(h winapi.HWND, p winapi.Point) {
	s.logf("home %x %q from %v to %v", h, winapi.Title(h), at(h), p)
	if !place(h, p) {
		s.logf("home %x %q: the move was refused, Chase sends it again", h, winapi.Title(h))
	}
	s.homing[h] = homing{to: p, at: time.Now()}
}

func (s *Service) sendHomeRect(h winapi.HWND, r winapi.Rect) {
	p := winapi.Point{X: r.Left, Y: r.Top}
	s.logf("home %x %q resized from %v to %v", h, winapi.Title(h), at(h), r)
	flags := uint32(homeFlags &^ (winapi.SwpNoSize | winapi.SwpNoRedraw))
	if !winapi.SetWindowPos(h, 0, r.Left, r.Top, r.W(), r.H(), flags) {
		s.logf("home %x %q: the sized move was refused, Chase sends it again", h, winapi.Title(h))
	}
	s.homing[h] = homing{to: p, at: time.Now()}
}

// Chase sends once more the windows sent home that are not there yet, as
// an app busy at the time, or one that puts its window back where it
// was, leaves them. One that will not go is fitted onto the nearest
// display instead: a window off the desktop that is not parked is one
// nobody can find. Call it now and then.
func (s *Service) Chase() {
	now := time.Now()
	for h, g := range s.homing {
		switch {
		case !winapi.IsWindow(h) || s.IsParked(h) || arrived(h, g.to):
			delete(s.homing, h)
		case now.Sub(g.at) < chaseAfter:
		case g.tries < chaseTries:
			s.logf("chase %x %q at %v, not home at %v yet", h, winapi.Title(h), at(h), g.to)
			place(h, g.to)
			g.at, g.tries = now, g.tries+1
			s.homing[h] = g
		default:
			s.logf("chase %x %q gave up on %v at %v: fitted on screen", h, winapi.Title(h), g.to, at(h))
			fit(h)
			delete(s.homing, h)
		}
	}
}

// Settle waits up to d for the windows sent home to get there, sending
// them once more halfway, and fits those that do not onto the nearest
// display: for when nothing will chase them later, as Stage Manager quits.
func (s *Service) Settle(d time.Duration) {
	start := time.Now()
	resent := false
	for {
		for h, g := range s.homing {
			if !winapi.IsWindow(h) || s.IsParked(h) || arrived(h, g.to) {
				delete(s.homing, h)
			}
		}
		if len(s.homing) == 0 {
			return
		}
		el := time.Since(start)
		if el >= d {
			break
		}
		if !resent && el >= d/2 {
			resent = true
			for h, g := range s.homing {
				place(h, g.to)
			}
		}
		// Short against the time apps take to move a window, so that
		// quitting waits hardly longer than the slowest of them.
		time.Sleep(20 * time.Millisecond)
	}
	for h := range s.homing {
		fit(h)
	}
	clear(s.homing)
}

// at is where a window shows, or for a minimized one where it comes back.
func at(h winapi.HWND) winapi.Rect {
	if winapi.IsIconic(h) {
		if r, _, ok := winapi.RestoredRect(h); ok {
			return r
		}
	}
	return winapi.WindowRect(h)
}

// arrived reports whether a window sent to p got there, or at least is
// where the displays show it.
func arrived(h winapi.HWND, p winapi.Point) bool {
	r := at(h)
	return r.Left == p.X && r.Top == p.Y || !winapi.MostlyOffscreen(r)
}

// fit moves a window as little as it takes onto the nearest display.
func fit(h winapi.HWND) {
	r := winapi.FitOnScreen(at(h))
	place(h, winapi.Point{X: r.Left, Y: r.Top})
}

// place moves a window home to p, or a minimized one to come back there,
// and reports whether Windows took the move.
func place(h winapi.HWND, p winapi.Point) bool {
	if winapi.IsIconic(h) {
		return winapi.MoveRestored(h, p)
	}
	return land(h, p)
}

// raising counts the calls to raise: the last one asked for is the order
// that counts, and one not yet begun gives way to it.
var raising atomic.Uint64

// raiseAsk is how long raise waits for an app to answer before it sends
// its move off instead: far above what a working app takes, short enough
// not to hold the raise up noticeably.
const raiseAsk = 100 * time.Millisecond

// raiseOrder keeps the raises one at a time. They used to run together,
// and the one asked for while another was midway through ended it there,
// leaving the windows it had not raised yet under the ones it had: two
// displays' overviews landing in the same frame kept the wrong window of
// an app in front. A raise begun now finishes its order whole; those
// asked for meanwhile wait, and all but the last give way when they get
// their turn.
var raiseOrder sync.Mutex

// raise puts windows above the others, the first in front, their dialogs
// coming along. Moves sent off without waiting are taken by each app when
// it gets to them, so windows of different apps raised that way end up in
// whatever order the apps happen to answer in, and swap places a moment
// after they land. These wait for each app in turn instead, on a goroutine
// of their own so that a slow app cannot hold the main thread; an app
// that hangs gets its move sent off, not to hold up the windows after it.
func raise(hs []winapi.HWND) {
	const flags = winapi.SwpNoMove | winapi.SwpNoSize | winapi.SwpNoActivate | winapi.SwpNoRedraw
	gen := raising.Add(1)
	go func() {
		// A newer raise was asked for since, whose order is the one that
		// counts: this one would only flash its windows above before it.
		// Asked before waiting too, so that raises piling up behind one a
		// slow app holds give way without waiting for their turn.
		if raising.Load() != gen {
			return
		}
		raiseOrder.Lock()
		defer raiseOrder.Unlock()
		if raising.Load() != gen {
			return
		}
		for _, h := range slices.Backward(hs) {
			// IsHung only tells once an app has not answered for five
			// seconds: one that has just stopped would hold the lock that
			// long, and every raise after it.
			if !winapi.Responsive(h, raiseAsk) || !winapi.SetWindowPos(h, winapi.HwndTop, 0, 0, 0, 0, flags) {
				winapi.SetWindowPos(h, winapi.HwndTop, 0, 0, 0, 0, flags|winapi.SwpAsyncWindowPos)
			}
		}
	}()
}

// Rehome changes where a parked window goes back to, and moves the homes
// of its parked dialogs along. A home on another display moves the window
// to wait by that one instead, so that it takes that display's DPI while
// out of sight rather than rescale as it lands.
func (s *Service) Rehome(h winapi.HWND, home winapi.Rect) {
	p, ok := s.parked[h]
	if !ok || s.closed {
		return
	}
	home = onDesktopFor(h, home)
	dx, dy := home.Left-p.Home.Left, home.Top-p.Home.Top
	var sx, sy int32
	if winapi.MonitorFromRect(home) != winapi.MonitorFromRect(p.Home) {
		spot := spotFor(home)
		sx, sy = spot.X-p.Spot.X, spot.Y-p.Spot.Y
	}
	for w, q := range s.group(h) {
		q.Home = q.Home.Offset(dx, dy)
		if sx != 0 || sy != 0 {
			q.Spot = winapi.Point{X: q.Spot.X + sx, Y: q.Spot.Y + sy}
			q.At = time.Now()
			// One home for a peek goes to its new spot as it is
			// lowered.
			if !s.lifted[w] {
				move(w, q.Spot)
			}
		}
		s.parked[w] = q
	}
	s.logf("rehome %x %q to %v", h, winapi.Title(h), home)
	s.save()
}

// Lift puts a parked window and its parked dialogs home for a moment,
// where they stay parked and keep their place in the z-order, until Lower.
// Windows' peek at a window from its taskbar thumbnail shows it where it
// is, so one off the desktop would show nothing.
func (s *Service) Lift(h winapi.HWND) {
	for w, to := range s.homes(h) {
		if s.lifted[w] {
			continue
		}
		p := s.parked[w]
		if p.Hidden {
			s.unhideStubborn(w, &p)
		}
		land(w, to)
		p.At = time.Now()
		s.parked[w] = p
		s.lifted[w] = true
	}
}

// Lower takes the windows Lift put home back to where they wait.
func (s *Service) Lower() {
	for w := range s.lifted {
		if p, ok := s.parked[w]; ok {
			move(w, p.Spot)
			if p.Clamped || s.stubborn[w] {
				s.hideStubborn(w, &p)
			}
			p.At = time.Now()
			s.parked[w] = p
		}
	}
	clear(s.lifted)
}

// RestoreAll brings every parked window home. It is safe while quitting.
func (s *Service) RestoreAll() {
	to := map[winapi.HWND]winapi.Point{}
	for h, p := range s.parked {
		if p.Owner == 0 {
			maps.Copy(to, s.homes(h))
		}
	}
	// A dialog whose owner is no longer parked goes home on its own.
	for h, p := range s.parked {
		if _, ok := to[h]; !ok {
			home := onDesktopFor(h, p.Home)
			to[h] = winapi.Point{X: home.Left, Y: home.Top}
		}
	}
	for h, p := range to {
		if winapi.IsWindow(h) {
			if orig, ok := s.parked[h]; ok && orig.Hidden {
				s.unhideStubborn(h, &orig)
			}
			s.sendHome(h, p)
			winapi.Redraw(h)
		}
	}
	s.parked = map[winapi.HWND]parked{}
	clear(s.lifted)
	s.save()
	s.Flush()
}

// ReparkVisible moves any parked window (and its parked dialogs) whose parking
// spot now overlaps a visible display—such as when a remote session restores a
// higher native resolution or a monitor is added—back outside the new virtual
// desktop while preserving every window's recorded Home rectangle.
func (s *Service) ReparkVisible() int {
	if s.closed || len(s.parked) == 0 {
		return 0
	}
	desk := winapi.VirtualScreen()
	moved := 0
	changed := false
	// Move root parked windows first, carrying their parked dialogs along.
	for h, p := range s.parked {
		if p.Owner != 0 || s.lifted[h] {
			continue
		}
		if !winapi.IsWindow(h) {
			delete(s.parked, h)
			changed = true
			continue
		}
		if winapi.IsIconic(h) || winapi.IsHung(h) {
			continue
		}
		r := winapi.WindowRect(h)
		if !desk.Intersects(r) || !winapi.OnAnyMonitor(r) {
			continue
		}
		spot := spotFor(p.Home)
		if !move(h, spot) {
			continue
		}
		dx, dy := spot.X-p.Spot.X, spot.Y-p.Spot.Y
		now := time.Now()
		s.logf("repark %x %q from visible %v to %v", h, winapi.Title(h), r, spot)
		p.Spot = spot
		p.At = now
		p.Clamped = false
		s.parked[h] = p
		moved++
		changed = true
		for w, q := range s.group(h) {
			if w == h || s.lifted[w] || !winapi.IsWindow(w) || winapi.IsIconic(w) || winapi.IsHung(w) {
				continue
			}
			ds := winapi.Point{X: q.Spot.X + dx, Y: q.Spot.Y + dy}
			dr := winapi.WindowRect(w)
			if dr.Empty() || winapi.OnAnyMonitor(winapi.Rect{Left: ds.X, Top: ds.Y, Right: ds.X + dr.W(), Bottom: ds.Y + dr.H()}) {
				ds = spotFor(q.Home)
			}
			if move(w, ds) {
				q.Spot = ds
				q.At = now
				s.parked[w] = q
			}
		}
	}
	// Catch any remaining orphan parked dialog whose spot fell onto a display.
	for h, p := range s.parked {
		if p.Owner == 0 || s.lifted[h] || !winapi.IsWindow(h) || winapi.IsIconic(h) || winapi.IsHung(h) {
			continue
		}
		r := winapi.WindowRect(h)
		if !desk.Intersects(r) || !winapi.OnAnyMonitor(r) {
			continue
		}
		spot := spotFor(p.Home)
		if move(h, spot) {
			p.Spot = spot
			p.At = time.Now()
			s.parked[h] = p
			moved++
			changed = true
		}
	}
	if changed {
		s.save()
	}
	return moved
}

// nearSpot reports whether r's top-left corner lies within tol pixels of spot
// (handling small WM_DPICHANGED adjustments near a parking spot).
func nearSpot(r winapi.Rect, spot winapi.Point, tol int32) bool {
	dx := r.Left - spot.X
	if dx < 0 {
		dx = -dx
	}
	dy := r.Top - spot.Y
	if dy < 0 {
		dy = -dy
	}
	return dx <= tol && dy <= tol
}

// CollectEscaped forgets windows that closed and returns the parked
// windows something else moved back onto the desktop, as Windows does when
// it re-maximizes windows after the work area changes.
func (s *Service) CollectEscaped() []winapi.HWND {
	var escaped []winapi.HWND
	changed := false
	desk := winapi.VirtualScreen()
	for h, p := range s.parked {
		if !winapi.IsWindow(h) {
			delete(s.parked, h)
			delete(s.stubborn, h)
			changed = true
			continue
		}
		// A window lifted for a peek is home on purpose, not escaped.
		if s.lifted[h] {
			continue
		}
		if winapi.IsIconic(h) || winapi.IsHung(h) {
			continue
		}
		r := winapi.WindowRect(h)
		// If display expansion (e.g. remote super-screen) covered p.Spot and
		// WM_DPICHANGED nudged r slightly around p.Spot, re-park off the new
		// desktop while preserving p.Home rather than dropping or misclassifying it.
		spotRect := winapi.Rect{Left: p.Spot.X, Top: p.Spot.Y, Right: p.Spot.X + max(r.W(), 1), Bottom: p.Spot.Y + max(r.H(), 1)}
		if !p.Clamped && nearSpot(r, p.Spot, 120) && winapi.OnAnyMonitor(spotRect) && desk.Intersects(r) && winapi.OnAnyMonitor(r) {
			spot := spotFor(p.Home)
			if move(h, spot) {
				s.logf("repark %x %q after display expansion from %v (spot %v) to %v", h, winapi.Title(h), r, p.Spot, spot)
				p.Spot = spot
				p.At = time.Now()
				s.parked[h] = p
				changed = true
			}
			continue
		}
		// If a newly parked window already processed SetWindowPos and clamped
		// itself onto the monitor edge (e.g. QQ Music stopping 100px inside
		// the right edge), hide it immediately without waiting for settle.
		if (r.Left != p.Spot.X || r.Top != p.Spot.Y) && winapi.MostlyOffscreen(r) {
			s.logf("parked %x %q moved itself from %v to %v", h, winapi.Title(h), p.Spot, r)
			p.Spot = winapi.Point{X: r.Left, Y: r.Top}
			p.Clamped = true
			if p.Owner == 0 {
				s.stubborn[h] = true
			}
			if !p.Hidden && desk.Intersects(r) && winapi.OnAnyMonitor(r) {
				if s.hideStubborn(h, &p) {
					s.logf("hid stubborn parked %x %q layered=%v at %v", h, winapi.Title(h), p.Layered, r)
				}
			}
			s.parked[h] = p
			if p.Owner == 0 && p.Hidden {
				for w, q := range s.group(h) {
					if w != h && !q.Hidden && winapi.OnAnyMonitor(winapi.WindowRect(w)) {
						if s.hideStubborn(w, &q) {
							q.Clamped = true
							s.parked[w] = q
						}
					}
				}
			}
			changed = true
			continue
		}
		if time.Since(p.At) < settle {
			continue
		}
		if r.Left == p.Spot.X && r.Top == p.Spot.Y {
			if p.Clamped {
				// Already handled as a self-clamping app; ensure it stays hidden
				// if visible on a monitor and avoid move/save ping-pong.
				if !p.Hidden && desk.Intersects(r) && winapi.OnAnyMonitor(r) {
					if s.hideStubborn(h, &p) {
						s.parked[h] = p
					}
				}
				continue
			}
			if !desk.Intersects(r) || !winapi.OnAnyMonitor(r) {
				continue
			}
			// Display resolution or layout expanded so the old parking spot
			// now peeks onto a visible monitor; silently re-park outside it.
			spot := spotFor(p.Home)
			if move(h, spot) {
				s.logf("repark %x %q from exposed spot %v to %v", h, winapi.Title(h), p.Spot, spot)
				p.Spot = spot
				p.At = time.Now()
				s.parked[h] = p
				changed = true
			}
			continue
		}
		s.logf("parked %x %q escaped to %v", h, winapi.Title(h), r)
		if p.Hidden {
			s.unhideStubborn(h, &p)
		}
		delete(s.parked, h)
		changed = true
		if p.Owner == 0 && winapi.OnAnyMonitor(r) {
			escaped = append(escaped, h)
		}
	}
	if changed {
		s.save()
	}
	return escaped
}

// entry is a parked window in the journal, which is a bare JSON array of
// them. The keys are the field names every version so far has written:
// renaming one would decode an older journal with zeros and send its
// windows to the corner of the desktop (TestJournalFormat). The format
// stays readable by older versions, should one be run again.
type entry struct {
	Handle uint64 `json:"Handle"`
	HomeX  int32  `json:"HomeX"`
	HomeY  int32  `json:"HomeY"`
	SpotX  int32  `json:"SpotX"`
	SpotY  int32  `json:"SpotY"`
}

// aside keeps a journal that cannot be read where the next run cannot
// take it: renamed aside when nothing holds it, copied when something
// does, as a scanner may for a moment at startup — a rename over a file
// like that fails, and the copy is the one way the original's bytes,
// all that knows its windows' homes, outlive the run that starts from
// no journal. It reports whether the original is still in place.
func aside(path string) bool {
	bad := asideName(path)
	if err := os.Rename(path, bad); err == nil {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	if err := os.WriteFile(bad, data, 0o644); err != nil {
		log.Println("stagebar: keeping the journal aside:", err)
	}
	return true
}

// asideName is where Recover keeps a journal it cannot read: itself with
// .bad, or, taken already by an earlier one, timestamped beside it, so
// that a second broken journal does not take the first's place: it is
// all that knows where its windows belong.
func asideName(path string) string {
	if _, err := os.Stat(path + ".bad"); err != nil {
		return path + ".bad"
	}
	return fmt.Sprintf("%s.bad.%d", path, time.Now().Unix())
}

// Recover brings back the windows a previous run left parked, and follows
// them until they get there as Unpark does. A journal that cannot be read
// is kept aside rather than deleted: it is all that knows those homes.
func (s *Service) Recover() {
	s.Flush()
	entries, err := readJournal(s.journal)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("stagebar: the journal of parked windows cannot be read, kept as %s: %v", asideName(s.journal), err)
		aside(s.journal)
		return
	}
	for _, e := range entries {
		if h, p, ok := journalHome(e); ok {
			winapi.RecoverLayered(h)
			winapi.ResetWindowRgn(h)
			s.sendHome(h, p)
			winapi.Redraw(h)
		}
	}
	if err := os.Remove(s.journal); err != nil {
		log.Println("stagebar: removing the journal of parked windows:", err)
	}
}

// Rescue brings back every window the journal in dir says is parked, from
// any goroutine and without the Service: the last resort when the thread
// that owns the Service stops answering. It leaves the journal in place.
func Rescue(dir string) int {
	entries, err := readJournal(filepath.Join(dir, journalName))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if h, p, ok := journalHome(e); ok {
			winapi.RecoverLayered(h)
			winapi.ResetWindowRgn(h)
			place(h, p)
			winapi.Redraw(h)
			n++
		}
	}
	return n
}

// readJournal reads the entries of the journal at path.
func readJournal(path string) ([]entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []entry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return entries, nil
}

// journalHome says where a window the journal lists goes back to: one
// still where it was parked or, moved by its app since, still off the
// desktop. Skipping one of those would leave it where nobody can reach it:
// the journal is all that knows its home.
func journalHome(e entry) (winapi.HWND, winapi.Point, bool) {
	h := winapi.HWND(e.Handle)
	if !winapi.IsWindow(h) {
		return 0, winapi.Point{}, false
	}
	r := at(h)
	if (r.Left != e.SpotX || r.Top != e.SpotY) && !winapi.MostlyOffscreen(r) {
		return 0, winapi.Point{}, false
	}
	home := onDesktopFor(h, winapi.Rect{Left: e.HomeX, Top: e.HomeY, Right: e.HomeX + r.W(), Bottom: e.HomeY + r.H()})
	return h, winapi.Point{X: home.Left, Y: home.Top}, true
}

// onDesktop returns where a window can go back to, pulling any window that
// overflows its display back near the monitor's center.
func onDesktop(home winapi.Rect) winapi.Rect {
	return onDesktopFor(0, home)
}

func onDesktopFor(h winapi.HWND, home winapi.Rect) winapi.Rect {
	if h != 0 && winapi.IsZoomed(h) {
		return home
	}
	return onDesktopIn(home, winapi.Monitors(), uintptr(h))
}

// onDesktopIn returns home unchanged when its visible frame fits cleanly on
// the connected displays; if any edge clips into the void outside all
// displays (or past the monitor's work-area top/bottom), it brings the window
// back near the center of its target display with a subtle per-window stagger
// so multiple rescued windows do not pile on the exact same pixel.
func onDesktopIn(home winapi.Rect, mons []winapi.Monitor, seed uintptr) winapi.Rect {
	return onDesktopInAvoiding(home, mons, seed, nil)
}

func onDesktopInAvoiding(home winapi.Rect, mons []winapi.Monitor, seed uintptr, peers []winapi.Point) winapi.Rect {
	if len(mons) == 0 || home.Empty() {
		return home
	}
	mon, ok := targetMonitor(home, mons)
	if !ok {
		return centerNearMonitorAvoiding(home, mons[0], seed, peers)
	}
	if !overflowsMonitors(home, mon, mons) {
		return home
	}
	return centerNearMonitorAvoiding(home, mon, seed, peers)
}

// targetMonitor returns the monitor that shares the largest visible area with
// r, or false when r does not overlap any connected monitor at all.
func targetMonitor(r winapi.Rect, mons []winapi.Monitor) (winapi.Monitor, bool) {
	var best winapi.Monitor
	var bestArea int64
	for _, m := range mons {
		w := int64(min(r.Right, m.Monitor.Right) - max(r.Left, m.Monitor.Left))
		h := int64(min(r.Bottom, m.Monitor.Bottom) - max(r.Top, m.Monitor.Top))
		if w > 0 && h > 0 && w*h > bestArea {
			best, bestArea = m, w*h
		}
	}
	return best, bestArea > 0
}

func pointOnAny(x, y int32, mons []winapi.Monitor) bool {
	p := winapi.Point{X: x, Y: y}
	for _, m := range mons {
		if m.Monitor.Contains(p) {
			return true
		}
	}
	return false
}

// overflowsMonitors reports whether r's visible body (inset past Windows'
// invisible resize shadow borders) clips past the connected monitors or the
// top/bottom of its monitor's work area.
func overflowsMonitors(r winapi.Rect, mon winapi.Monitor, mons []winapi.Monitor) bool {
	if r == mon.Monitor {
		return false
	}
	scale := max(mon.Scale(), 1.0)
	margin := int32(16 * scale)
	topPad := int32(8 * scale)
	// Shrink symmetrically past DWM invisible borders while keeping a valid
	// interior box even for tiny windows.
	mx := min(margin, max(r.W()/4, 0))
	my := min(margin, max(r.H()/4, 0))
	vis := winapi.Rect{
		Left:   r.Left + mx,
		Top:    r.Top + min(topPad, my),
		Right:  r.Right - mx,
		Bottom: r.Bottom - my,
	}
	if vis.Empty() {
		return false
	}
	midY := vis.Top + vis.H()/2
	if !pointOnAny(vis.Left, midY, mons) || !pointOnAny(vis.Right-1, midY, mons) {
		return true
	}
	work := mon.Work
	if work.Empty() {
		work = mon.Monitor
	}
	if vis.Top < work.Top {
		return true
	}
	if vis.Bottom > work.Bottom && r.H() <= work.H() {
		return true
	}
	if !work.Empty() && (r.W() > work.W()+2*mx || r.H() > work.H()+2*my) {
		return true
	}
	return false
}

// centerNearMonitor places r near the center of mon.Monitor with a gentle
// deterministic-per-window stagger, clamped strictly inside mon.Work so it
// never overlaps the sidebar, taskbar, or screen edges.
func centerNearMonitor(r winapi.Rect, mon winapi.Monitor, seed uintptr) winapi.Rect {
	return centerNearMonitorAvoiding(r, mon, seed, nil)
}

// centerNearMonitorAvoiding places r near the center of mon.Monitor while
// steering clear of sibling window corners in peers by at least a comfortable
// clickable margin (deadX/deadY) so stacked windows are visibly staggered and
// easy to click (never buried or left as a tiny sliver).
func centerNearMonitorAvoiding(r winapi.Rect, mon winapi.Monitor, seed uintptr, peers []winapi.Point) winapi.Rect {
	work := mon.Work
	if work.Empty() {
		work = mon.Monitor
	}
	scale := max(mon.Scale(), 1.0)
	cx := mon.Monitor.Left + mon.Monitor.W()/2
	cy := mon.Monitor.Top + mon.Monitor.H()/2
	fitW, fitH := r.W(), r.H()
	if work.W() > 0 && work.H() > 0 {
		fitW = min(fitW, work.W())
		fitH = min(fitH, work.H())
	}
	maxX := work.Right - fitW
	maxY := work.Bottom - fitH
	clamp := func(x, y int32) (int32, int32) {
		if fitW >= work.W() {
			x = work.Left
		} else {
			x = max(work.Left, min(x, maxX))
		}
		if fitH >= work.H() {
			y = work.Top
		} else {
			y = max(work.Top, min(y, maxY))
		}
		return x, y
	}
	var h uint64
	var jx, jy int32
	if seed != 0 {
		h = uint64(seed)*0x9e3779b97f4a7c15 + 0xbf58476d1ce4e5b9
		h ^= h >> 30
		h *= 0xbf58476d1ce4e5b9
		h ^= h >> 27
		const spreadX, spreadY = 48, 30
		jx = int32(float64(int64(h%uint64(2*spreadX+1))-spreadX) * scale)
		jy = int32(float64(int64((h>>16)%uint64(2*spreadY+1))-spreadY) * scale)
	}
	bx, by := clamp(cx-fitW/2+jx, cy-fitH/2+jy)
	if len(peers) == 0 {
		return winapi.Rect{Left: bx, Top: by, Right: bx + fitW, Bottom: by + fitH}
	}
	deadX := int32(76 * scale)
	deadY := int32(48 * scale)
	stepX := int32(112 * scale)
	stepY := int32(58 * scale)
	// Build organic candidates around the monitor center: left, right, up,
	// down, diagonals (1st & 2nd ring), plus opposite work-area corners as
	// fallback for very wide windows with tight slack.
	signX := int32(1)
	if (h>>8)&1 != 0 {
		signX = -1
	}
	signY := int32(1)
	if (h>>9)&1 != 0 {
		signY = -1
	}
	raw := [][2]int32{
		{bx, by},
		{bx + signX*stepX, by + signY*stepY},
		{bx - signX*stepX, by - signY*stepY},
		{bx + signX*stepX, by - signY*stepY},
		{bx - signX*stepX, by + signY*stepY},
		{bx + signX*stepX, by},
		{bx - signX*stepX, by},
		{bx, by + signY*stepY},
		{bx, by - signY*stepY},
		{bx + signX*2*stepX, by + signY*stepY},
		{bx - signX*2*stepX, by - signY*stepY},
		{bx + signX*2*stepX, by},
		{bx - signX*2*stepX, by},
		{bx + signX*stepX, by + signY*2*stepY},
		{bx - signX*stepX, by - signY*2*stepY},
		{work.Left, work.Top},
		{maxX, work.Top},
		{work.Left, maxY},
		{maxX, maxY},
	}
	abs32 := func(v int32) int32 {
		if v < 0 {
			return -v
		}
		return v
	}
	bestClear := false
	bestClearDist := int64(1 << 62)
	bestClearX, bestClearY := bx, by
	bestFallbackScore := float64(-1)
	bestFallbackX, bestFallbackY := bx, by

	for _, cand := range raw {
		x, y := clamp(cand[0], cand[1])
		clearAll := true
		minRatio := 1e9
		for _, p := range peers {
			dx := abs32(x - p.X)
			dy := abs32(y - p.Y)
			if dx < deadX && dy < deadY {
				clearAll = false
			}
			rx := float64(dx) / float64(max(deadX, 1))
			ry := float64(dy) / float64(max(deadY, 1))
			ratio := max(rx, ry)
			if ratio < minRatio {
				minRatio = ratio
			}
		}
		cdx := int64(x - bx)
		cdy := int64(y - by)
		cdist := cdx*cdx + cdy*cdy
		if clearAll {
			if !bestClear || cdist < bestClearDist {
				bestClear = true
				bestClearDist = cdist
				bestClearX, bestClearY = x, y
			}
		} else if minRatio > bestFallbackScore {
			bestFallbackScore = minRatio
			bestFallbackX, bestFallbackY = x, y
		}
	}
	x, y := bestFallbackX, bestFallbackY
	if bestClear {
		x, y = bestClearX, bestClearY
	}
	return winapi.Rect{Left: x, Top: y, Right: x + fitW, Bottom: y + fitH}
}

// parkOne moves a window to the spot place picks for it from where it is,
// to come back to the home place picks.
func (s *Service) parkOne(h, owner winapi.HWND, place func(r winapi.Rect) (home winapi.Rect, spot winapi.Point)) bool {
	if !winapi.IsWindow(h) || winapi.IsIconic(h) {
		s.logf("park %x %q refused: minimized or gone", h, winapi.Title(h))
		return false
	}
	r := winapi.WindowRect(h)
	// Parking a window that is already off the desktop would make the
	// parking spot its home, and it could never come back.
	if r.Empty() || !winapi.OnAnyMonitor(r) {
		s.logf("park %x %q refused: off the desktop at %v", h, winapi.Title(h), r)
		return false
	}
	home, spot := place(r)
	if owner == 0 {
		home = s.resolveHome(h, home, nil)
		spot = spotFor(home)
	}
	if !move(h, spot) {
		return false
	}
	s.parked[h] = parked{Home: home, Spot: spot, Owner: owner, At: time.Now()}
	s.logf("park %x %q from %v home %v spot %v owner %x", h, winapi.Title(h), r, home, spot, owner)
	return true
}

// alone places a window parked on its own. One the displays hardly show,
// as one that stopped at the edge the last time it was parked, comes back
// where they show it whole.
func alone(r winapi.Rect) (winapi.Rect, winapi.Point) {
	home := onDesktop(r)
	return home, spotFor(home)
}

// spotFor picks a place off the desktop whose nearest display is still
// the window's own, so that apps aware of per-monitor DPI never rescale.
func spotFor(home winapi.Rect) winapi.Point {
	desk := winapi.VirtualScreen()
	mon := winapi.MonitorFromRect(home)
	candidates := []winapi.Point{
		{X: desk.Right + gap, Y: home.Top},
		{X: desk.Left - home.W() - gap, Y: home.Top},
		{X: home.Left, Y: desk.Bottom + gap},
		{X: home.Left, Y: desk.Top - home.H() - gap},
	}
	for _, p := range candidates {
		if winapi.MonitorFromRect(winapi.Rect{Left: p.X, Top: p.Y, Right: p.X + home.W(), Bottom: p.Y + home.H()}) == mon {
			return p
		}
	}
	return candidates[0]
}

// move takes a window to p, keeping its place in the z-order.
func move(h winapi.HWND, p winapi.Point) bool {
	return winapi.SetWindowPos(h, 0, p.X, p.Y, 0, 0, moveFlags)
}

// land is move for a window coming back onto the desktop (homeFlags).
func land(h winapi.HWND, p winapi.Point) bool {
	return winapi.SetWindowPos(h, 0, p.X, p.Y, 0, 0, homeFlags)
}

// save snapshots the parked windows and queues an atomic journal flush on a
// serialized background goroutine so disk FlushFileBuffers stalls never block
// the main UI thread.
func (s *Service) save() {
	var entries []entry
	if len(s.parked) > 0 {
		entries = make([]entry, 0, len(s.parked))
		for h, p := range s.parked {
			entries = append(entries, entry{uint64(h), p.Home.Left, p.Home.Top, p.Spot.X, p.Spot.Y})
		}
	}
	s.saveMu.Lock()
	s.pendingEntries = entries
	s.pendingDirty = true
	if !s.writerRunning {
		s.writerRunning = true
		go s.runJournalWriter()
	}
	s.saveMu.Unlock()
}

func (s *Service) runJournalWriter() {
	for {
		s.saveMu.Lock()
		if !s.pendingDirty {
			s.writerRunning = false
			if s.flushCh != nil {
				close(s.flushCh)
				s.flushCh = nil
			}
			s.saveMu.Unlock()
			return
		}
		entries := s.pendingEntries
		s.pendingEntries = nil
		s.pendingDirty = false
		s.saveMu.Unlock()

		if len(entries) == 0 {
			if err := os.Remove(s.journal); err != nil && !errors.Is(err, fs.ErrNotExist) {
				log.Println("stagebar: removing the journal of parked windows:", err)
			}
			continue
		}
		if err := writeJournal(s.journal, entries); err != nil {
			log.Println("stagebar: writing the journal of parked windows:", err)
		}
	}
}

// writeJournal replaces the journal at path whole: written beside it and
// renamed over it, so that a run killed while writing leaves the journal
// as it was rather than half of one, which recovery could not read. The
// copy is pushed to the disk before the rename takes its place: power
// lost in between would leave a journal that is empty, and the windows
// it alone knew the homes of fit nowhere better than the nearest
// display's middle.
func writeJournal(path string, entries []entry) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := writeSynced(tmp, data); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// writeSynced writes bytes to a new file and sees them to the disk.
func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
