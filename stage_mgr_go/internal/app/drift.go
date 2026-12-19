package app

import (
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/parking"
	"github.com/e1roy/stage_manager_for_windows/internal/settings"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
)

// newWindowFitGrace is how long after a window first appears we automatically
// recenter it if it spawns overflowing the current monitor (e.g. an app
// restoring an off-screen parked coordinate after an unclean exit, or bounds
// saved during an earlier higher-resolution remote session), covering both
// immediate activation and delayed async session-restore setBounds calls.
const newWindowFitGrace = 2500 * time.Millisecond

func shouldAutoFitNewWindow(firstSeen, now time.Time, userDragged, dragging bool) bool {
	if userDragged || dragging {
		return false
	}
	if firstSeen.IsZero() {
		return true
	}
	return now.Sub(firstSeen) <= newWindowFitGrace
}

func (a *App) visibleStagePeers(exclude winapi.HWND) []winapi.Point {
	var peers []winapi.Point
	for _, ow := range a.windows {
		if ow.HWND == exclude || ow.Iconic || a.park.IsParked(ow.HWND) || winapi.IsZoomed(ow.HWND) {
			continue
		}
		if _, over := parking.FitCentered(ow.HWND, ow.Rect); !over {
			peers = append(peers, winapi.Point{X: ow.Rect.Left, Y: ow.Rect.Top})
		}
	}
	return peers
}

func (a *App) fitNewOverflowingWindow(w *catalog.Window, peers []winapi.Point) (winapi.Point, bool) {
	if w.Iconic || a.park.IsParked(w.HWND) || winapi.IsZoomed(w.HWND) || winapi.IsHung(w.HWND) {
		return winapi.Point{}, false
	}
	next, ok := parking.FitCenteredAvoiding(w.HWND, w.Rect, peers)
	if !ok {
		return winapi.Point{}, false
	}
	oldRect := w.Rect
	dx, dy := next.Left-oldRect.Left, next.Top-oldRect.Top
	debugf("fit new overflowing %x %q from %v to %v", w.HWND, w.Title, oldRect, next)
	parking.FitWindowAsync(w.HWND, oldRect, next)
	for _, o := range catalog.OwnedWindows(w.HWND) {
		if or := winapi.WindowRect(o); !or.Empty() && winapi.MostlyOffscreen(or) {
			to := winapi.FitOnScreen(or.Offset(dx, dy))
			winapi.MoveAsync(o, to.Left, to.Top)
		}
	}
	w.Rect = next
	w.Frame = w.Frame.Offset(dx, dy)
	if next.W() < oldRect.W() {
		w.Frame.Right -= oldRect.W() - next.W()
	}
	if next.H() < oldRect.H() {
		w.Frame.Bottom -= oldRect.H() - next.H()
	}
	return winapi.Point{X: next.Left, Y: next.Top}, true
}

// closedWindowPos remembers where a program's window last rested before
// closing, so a new window of the same program that Windows shifts rightward
// by the left AppBar width can be pulled back to where the user left it.
type closedWindowPos struct {
	device string
	rect   winapi.Rect
}

// appBarDriftTarget checks whether cur is prev shifted right by workShift
// (the left AppBar width: Work.Left - Monitor.Left) — a well-known Windows
// bug in apps that save GetWindowRect screen coordinates and restore them
// through SetWindowPlacement workspace coordinates. If so, it returns the
// corrected screen position clamped inside work.
func appBarDriftTarget(prev, cur, work winapi.Rect, workShift int32) (winapi.Point, bool) {
	if workShift < 40 || prev.Empty() || cur.Empty() {
		return winapi.Point{}, false
	}
	const tol = 6
	if abs32(cur.W()-prev.W()) > tol || abs32(cur.H()-prev.H()) > tol {
		return winapi.Point{}, false
	}
	if abs32(cur.Top-prev.Top) > tol {
		return winapi.Point{}, false
	}
	expectedX := prev.Left + workShift
	// Apps near the right side of the display get clamped to Work.Right - W
	// when Windows adds workShift; treat that clamped X as drift too, as long
	// as the window actually moved right.
	maxX := work.Right - cur.W()
	clampedExpected := expectedX
	if maxX < clampedExpected {
		clampedExpected = maxX
	}
	dx := cur.Left - prev.Left
	if dx < 20 {
		return winapi.Point{}, false
	}
	if abs32(cur.Left-expectedX) > tol && abs32(cur.Left-clampedExpected) > tol {
		return winapi.Point{}, false
	}
	targetX := prev.Left
	if targetX < work.Left {
		targetX = work.Left
	}
	if targetX+cur.W() > work.Right && work.Right-cur.W() >= work.Left {
		targetX = work.Right - cur.W()
	}
	return winapi.Point{X: targetX, Y: prev.Top}, true
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// trackAndFixDrift tracks normal window resting positions and pulls back
// newly opened windows that Windows shifted rightward by the left fixed
// AppBar's width.
func (a *App) trackAndFixDrift(prevSeen map[winapi.HWND]bool, now time.Time) {
	if a.lastPos == nil {
		a.lastPos = map[string]closedWindowPos{}
	}
	if a.livePos == nil {
		a.livePos = map[winapi.HWND]struct {
			prog   string
			device string
			rect   winapi.Rect
		}{}
	}
	// Record positions of windows that just closed since the last refresh.
	alive := make(map[winapi.HWND]bool, len(a.windows))
	progCount := make(map[string]int, len(a.windows))
	for _, w := range a.windows {
		alive[w.HWND] = true
		if w.Program != "" {
			progCount[w.Program]++
		}
	}
	for h, info := range a.livePos {
		if !alive[h] {
			a.lastPos[info.prog] = closedWindowPos{device: info.device, rect: info.rect}
			delete(a.livePos, h)
		}
	}

	// Check brand-new windows for left-AppBar rightward drift, and update
	// resting positions for existing visible non-maximized windows.
	for i := range a.windows {
		w := &a.windows[i]
		if w.Program == "" || w.Iconic || a.park.IsParked(w.HWND) {
			continue
		}
		if winapi.IsZoomed(w.HWND) {
			delete(a.livePos, w.HWND)
			continue
		}
		d := a.displayOf(*w)
		if d == nil || !a.managed(d) {
			continue
		}
		if !prevSeen[w.HWND] && progCount[w.Program] == 1 && a.settings.Mode == settings.Fixed && !a.right(d) {
			if prev, ok := a.lastPos[w.Program]; ok && prev.device == d.mon.Device {
				workShift := d.mon.Work.Left - d.mon.Monitor.Left
				if to, drifted := appBarDriftTarget(prev.rect, w.Rect, d.mon.Work, workShift); drifted {
					debugf("drift guard: %q (%x) moved from %v back to %v (shift=%d)", w.Title, w.HWND, w.Rect, to, workShift)
					if winapi.Move(w.HWND, to.X, to.Y) {
						dx, dy := to.X-w.Rect.Left, to.Y-w.Rect.Top
						w.Rect = w.Rect.Offset(dx, dy)
						w.Frame = w.Frame.Offset(dx, dy)
					}
					delete(a.lastPos, w.Program)
				}
			}
		}
		if shouldAutoFitNewWindow(a.seen[w.HWND], now, a.userDragged[w.HWND], a.drag != nil) {
			a.fitNewOverflowingWindow(w, a.visibleStagePeers(w.HWND))
		}
		if a.drag == nil || a.drag.h != w.HWND {
			a.livePos[w.HWND] = struct {
				prog   string
				device string
				rect   winapi.Rect
			}{prog: w.Program, device: d.mon.Device, rect: w.Rect}
		}
	}
}
