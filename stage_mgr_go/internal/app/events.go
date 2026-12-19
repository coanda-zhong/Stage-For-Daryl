package app

import (
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/catalog"
	"github.com/e1roy/stage_manager_for_windows/internal/settings"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
	"github.com/egoist/mygo"
)

// hookEvents listens to the system's window events, so that the stage
// follows Alt+Tab, taskbar clicks and new windows at once rather than on a
// polling tick. The hooks deliver on the main thread.
func (a *App) hookEvents() {
	a.unhook = winapi.HookWinEvents(func(event uint32, h winapi.HWND) {
		defer tookLong(time.Now(), func() string { return fmt.Sprintf("win event %#x for %x", event, h) })
		a.onWinEvent(event, h)
	},
		[2]uint32{winapi.EventSystemForeground, winapi.EventSystemForeground},
		[2]uint32{winapi.EventSystemMoveSizeStart, winapi.EventSystemMoveSizeEnd},
		[2]uint32{winapi.EventSystemMinimizeStart, winapi.EventSystemMinimizeStart},
		[2]uint32{winapi.EventSystemMinimizeEnd, winapi.EventSystemMinimizeEnd},
		[2]uint32{winapi.EventObjectCreate, winapi.EventObjectHide},
		[2]uint32{winapi.EventObjectLocationChange, winapi.EventObjectNameChange},
		[2]uint32{winapi.EventObjectCloaked, winapi.EventObjectUncloaked},
	)
}

// syncHooks installs or releases the keyboard and mouse hooks that take
// shortcuts and clicks from Windows (Win+D/Win+M, the minimize button,
// Win+Tab), each as the settings, the displays and quitting ask. Whether a
// hook is wanted depends on all three, so it runs after any of them
// changes: from syncDisplays, which applySettings and every change of the
// displays go through, and from shutdown. It is the only caller of the
// sync* functions of the hooks (TestHooksSyncTogether).
func (a *App) syncHooks() {
	a.syncWinDesktop()
	a.syncDesktopClick()
	a.syncMinButton()
	a.syncWinTab()
	a.syncFlash()
}

func (a *App) wantsFlash() bool {
	return a.settings.FlashBadge && !a.quitting && slices.ContainsFunc(a.displays, a.managed)
}

func (a *App) syncFlash() {
	want := a.wantsFlash()
	if want == (a.unhookFlash != nil) {
		return
	}
	if !want {
		a.unhookFlash()
		a.unhookFlash = nil
		if len(a.flashing) > 0 {
			clear(a.flashing)
			a.redraw()
		}
		return
	}
	unhook, err := winapi.HookShellFlash(func(h winapi.HWND) {
		post(func() { a.onShellFlash(h) })
	})
	if err != nil {
		log.Println("stagebar: watching taskbar flashes:", err)
	} else {
		a.unhookFlash = unhook
	}
}

func (a *App) onShellFlash(h winapi.HWND) {
	if !a.ready || a.quitting || !a.settings.FlashBadge || h == 0 {
		return
	}
	root := catalog.RootOwner(h)
	fg := winapi.Foreground()
	fgRoot := catalog.RootOwner(fg)
	if h == fg || root == fg || (root != 0 && root == fgRoot) {
		return
	}
	match := func() (winapi.HWND, bool) {
		for _, w := range a.windows {
			if w.HWND == h || (root != 0 && w.HWND == root) {
				return w.HWND, true
			}
		}
		return 0, false
	}
	target, ok := match()
	if !ok {
		a.windows = a.cat.Windows()
		target, ok = match()
	}
	if !ok {
		return
	}
	if a.flashing == nil {
		a.flashing = map[winapi.HWND]time.Time{}
	}
	a.flashing[target] = time.Now()
	debugf("flash alert on %x (raw %x)", target, h)
	a.redraw()
}

func (a *App) appFlashTime(g *group) (time.Time, bool) {
	if !a.settings.FlashBadge || len(a.flashing) == 0 || g == nil {
		return time.Time{}, false
	}
	var latest time.Time
	for _, w := range g.windows {
		if at, ok := a.flashing[w.HWND]; ok && at.After(latest) {
			latest = at
		}
	}
	return latest, !latest.IsZero()
}

func (a *App) clearWindowFlash(h winapi.HWND) bool {
	if len(a.flashing) == 0 || h == 0 {
		return false
	}
	root := catalog.RootOwner(h)
	removed := false
	if _, ok := a.flashing[h]; ok {
		delete(a.flashing, h)
		removed = true
	}
	if root != 0 {
		if _, ok := a.flashing[root]; ok {
			delete(a.flashing, root)
			removed = true
		}
	}
	return removed
}

func (a *App) clearAppsFlash(apps []string) {
	if len(a.flashing) == 0 || len(apps) == 0 {
		return
	}
	for _, w := range a.windows {
		if slices.Contains(apps, w.App) {
			delete(a.flashing, w.HWND)
		}
	}
}

// Take Win+D and Win+M whenever at least one display is managed so showing the
// desktop clears managed displays cleanly without fighting Windows Shell or
// bouncing windows back.
func (a *App) wantsWinDesktop() bool {
	return !a.quitting && slices.ContainsFunc(a.displays, a.managed)
}

func (a *App) wantsDesktopClick() bool {
	return (a.settings.ClickDesktopClears || a.settings.HideInactive) && !a.quitting && slices.ContainsFunc(a.displays, a.managed)
}

func (a *App) syncDesktopClick() {
	want := a.wantsDesktopClick()
	if want == (a.unhookDesktopClick != nil) {
		return
	}
	if !want {
		a.unhookDesktopClick()
		a.unhookDesktopClick = nil
		return
	}
	unhook, err := winapi.HookDesktopClick(func(c winapi.DesktopClick) {
		post(func() { a.onDesktopClick(c) })
	})
	if err != nil {
		log.Println("stagebar: watching desktop clicks:", err)
	} else {
		a.unhookDesktopClick = unhook
	}
}

func (a *App) syncWinDesktop() {
	want := a.wantsWinDesktop()
	if want == (a.unhookWinDesktop != nil) {
		return
	}
	if !want {
		a.unhookWinDesktop()
		a.unhookWinDesktop = nil
		return
	}
	// The keyboard hook only suppresses the native desktop/minimize action;
	// all stage and window work must happen on the main thread.
	unhook, err := winapi.HookWinDesktop(func() { post(a.clearStages) })
	if err != nil {
		log.Println("stagebar: taking Win+D/Win+M:", err)
	} else {
		a.unhookWinDesktop = unhook
	}
}

// stagesToClear includes a stage still in flight, but never an already
// empty one. A second Win+D must not bring anything back.
func (a *App) stagesToClear() []*display {
	var out []*display
	for _, d := range a.displays {
		if a.managed(d) && len(a.heading(d)) > 0 {
			out = append(out, d)
		}
	}
	return out
}

// desktopClearHold keeps automatic stage refill from popping windows back
// right after Win+D or a desktop click cleared them.
const desktopClearHold = 1200 * time.Millisecond

// desktopToggleCooldown prevents an accidental double-click in single-click
// mode from clearing the desktop on click 1 and immediately restoring on click 2.
const desktopToggleCooldown = 350 * time.Millisecond

// minimizeGuard keeps Windows' asynchronous Z-order handoff to a parked window
// from waking the previous stage after a manual minimize when
// MinimizeReturnPrevious is off.
const minimizeGuard = 600 * time.Millisecond

// desktopClickCounter turns consecutive blank-desktop clicks into single (1)
// and double (2) click counts on the main thread.
type desktopClickCounter struct {
	lastValid bool
	lastPt    winapi.Point
	lastTime  uint32
}

func (t *desktopClickCounter) reset() { *t = desktopClickCounter{} }

func (t *desktopClickCounter) count(pt winapi.Point, at, dblMs uint32) int {
	if dblMs < 200 || dblMs > 800 {
		dblMs = 500
	}
	const slop = 10
	dx := pt.X - t.lastPt.X
	if dx < 0 {
		dx = -dx
	}
	dy := pt.Y - t.lastPt.Y
	if dy < 0 {
		dy = -dy
	}
	if t.lastValid && at >= t.lastTime && at-t.lastTime <= dblMs && dx <= slop && dy <= slop {
		t.lastValid = false
		return 2
	}
	t.lastValid = true
	t.lastPt = pt
	t.lastTime = at
	return 1
}

// cancelPendingForeground drops any delayed foreground follow and pending
// minimize settlements so a desktop clear never bounces a window back up.
func (a *App) cancelPendingForeground() {
	a.fg.h = 0
	if a.fg.timer != nil {
		a.fg.timer.Stop()
		a.fg.timer = nil
	}
	for h, t := range a.minimizing {
		t.stop()
		delete(a.minimizing, h)
	}
	for _, d := range a.displays {
		d.refill = false
	}
}

// visibleWindowsOn returns the non-hidden windows currently showing on d.
func (a *App) visibleWindowsOn(d *display) []catalog.Window {
	var out []catalog.Window
	for _, w := range a.windows {
		if !a.hidden(w) && a.displayOf(w) == d {
			out = append(out, w)
		}
	}
	return out
}

// minimizeDisplayWindows captures fresh stills of visible windows on d and
// minimizes them without activating another window, leaving them listed as
// cards in the sidebar.
func (a *App) minimizeDisplayWindows(d *display, skipFullscreen bool) {
	if !a.live(d) {
		return
	}
	a.windows = a.cat.Windows()
	vis := a.visibleWindowsOn(d)
	if len(vis) == 0 {
		return
	}
	mon := d.mon.Monitor
	hs := make([]winapi.HWND, 0, len(vis))
	for _, w := range vis {
		if skipFullscreen && winapi.IsFullscreenOn(w.HWND, mon) {
			continue
		}
		hs = append(hs, w.HWND)
	}
	if len(hs) == 0 {
		return
	}
	a.desktopHoldUntil = time.Now().Add(desktopClearHold)
	a.cancelPendingForeground()
	a.media.capture(hs, false, 120*time.Millisecond, func() {
		if !a.live(d) {
			return
		}
		a.desktopHoldUntil = time.Now().Add(desktopClearHold)
		a.cancelPendingForeground()
		for _, h := range hs {
			if winapi.IsWindow(h) && !winapi.IsIconic(h) {
				winapi.MinimizeNoActivate(h)
			}
		}
		if len(vis) > 0 {
			d.model.Switch([]string{vis[0].App}, time.Now())
		}
		d.model.Switch(nil, time.Now())
		d.refill = false
		winapi.FocusDesktopShell()
		a.refreshSoon()
	})
}

func (a *App) clearStages() {
	if !a.ready || a.quitting {
		return
	}
	if a.anyOverview() {
		a.closeOverviews(nil)
	}
	a.desktopHoldUntil = time.Now().Add(desktopClearHold)
	a.minimizeGuardUntil = time.Now().Add(desktopClearHold)
	a.cancelPendingForeground()
	if !a.settings.HideInactive {
		for _, d := range a.displays {
			if a.managed(d) {
				a.minimizeDisplayWindows(d, false)
			}
		}
		return
	}
	cleared := false
	for _, d := range a.stagesToClear() {
		a.switchStage(d, nil, 0, false, false)
		cleared = true
	}
	if cleared {
		winapi.FocusDesktopShell()
	}
}

// desktopClickMatches reports whether clicks satisfies the configured desktop
// trigger mode.
func desktopClickMatches(mode settings.DesktopClickMode, clicks int) bool {
	if mode == settings.DesktopClickDouble {
		return clicks == 2
	}
	return clicks == 1
}

// pointHitsVisibleWindow reports whether pt lies inside any visible non-hidden
// catalog window on any display (including a window straddling monitor edges).
func (a *App) pointHitsVisibleWindow(pt winapi.Point) bool {
	for _, w := range a.windows {
		if !a.hidden(w) && w.Frame.Contains(pt) {
			return true
		}
	}
	return false
}

func isOwnProcessWindow(h winapi.HWND) bool {
	if h == 0 {
		return false
	}
	pid, _ := winapi.ProcessID(h)
	return pid != 0 && pid == uint32(os.Getpid())
}

// snapshotTransientOverlays records visible, uncloaked top-level floating/tool
// windows outside the normal stage catalog so a post-click check can tell if
// the click just dismissed or slid away a non-activating drawer (e.g. a
// clipboard bar or custom popup).
func (a *App) snapshotTransientOverlays() map[winapi.HWND]winapi.Rect {
	out := map[winapi.HWND]winapi.Rect{}
	self := uint32(os.Getpid())
	winapi.EnumWindows(func(h winapi.HWND) bool {
		if !winapi.IsWindowVisible(h) || winapi.IsIconic(h) || winapi.IsCloaked(h) {
			return true
		}
		if winapi.ExStyle(h)&winapi.WsExTransparent != 0 {
			return true
		}
		if winapi.IsDesktopWindow(h) || winapi.IsTaskbar(h) {
			return true
		}
		if pid, _ := winapi.ProcessID(h); pid == 0 || pid == self {
			return true
		}
		if a.park != nil && (a.park.IsParked(h) || a.park.IsParked(catalog.RootOwner(h))) {
			return true
		}
		if _, listed := a.listed(h); listed {
			return true
		}
		r := winapi.WindowRect(h)
		if !r.Empty() {
			out[h] = r
		}
		return true
	})
	return out
}

func anyTransientOverlayDismissedOrMoved(before map[winapi.HWND]winapi.Rect) winapi.HWND {
	for h, r0 := range before {
		if !winapi.IsWindow(h) || !winapi.IsWindowVisible(h) || winapi.IsCloaked(h) || winapi.WindowRect(h) != r0 {
			return h
		}
	}
	return 0
}

// pointHitsOwnChrome reports whether pt lies on Stage For Daryl's own
// interactive UI (Settings window, hot-corner button, or strip cards, lineup,
// and overview footer button). Blank space in the strip band returns false so
// clicking empty strip wallpaper clears the stage just like blank wallpaper.
func (a *App) pointHitsOwnChrome(d *display, pt winapi.Point) bool {
	if sw := a.settingsUI; sw != nil && sw.win != nil {
		sh := winapi.HWND(sw.win.NativeHandle())
		if winapi.IsWindowVisible(sh) && !winapi.IsIconic(sh) && winapi.FrameBounds(sh).Contains(pt) {
			return true
		}
	}
	if h := a.hint; h != nil && h.visible && winapi.WindowRect(h.hwnd).Contains(pt) {
		return true
	}
	if d.strip != nil && d.strip.visible && d.strip.rect.Contains(pt) {
		if d.strip.over(pt) || d.strip.overLineup(pt) {
			return true
		}
	}
	return false
}

// classifyBlankClick implements a lightbox-style blank-area hit test: any
// non-drag click inside display d's work/strip area that does NOT land on any
// visible window, dialog, popup menu, shell flyout, taskbar, or sidebar card
// counts as clicking blank backdrop, regardless of transparent GPU overlays or
// third-party wallpaper layers.
func (a *App) classifyBlankClick(d *display, c winapi.DesktopClick) (blank, onStrip bool) {
	if c.DownPopup {
		traceClick("reject pt=%v: popup/flyout/rename open at mouse-down (downTop=%#x)", c.UpPt, c.DownTop)
		return false, false
	}
	if c.DownDesktopSel > 0 {
		traceClick("reject pt=%v: desktop had %d selected icon(s) at mouse-down", c.UpPt, c.DownDesktopSel)
		return false, false
	}
	if d.strip != nil && d.strip.visible && (d.strip.dragging || d.strip.holding || a.cardDrag != nil) {
		traceClick("reject pt=%v: strip drag/hold", c.UpPt)
		return false, false
	}
	mon := winapi.MonitorInfo(d.mon.Handle)
	if mon.Monitor.Empty() {
		mon = d.mon
	}
	// If WindowFromPoint at mouse-down hit a sub-monitor non-desktop window
	// (such as a custom borderless tray menu that closed itself on button-up),
	// treat it as clicking that popup rather than blank wallpaper.
	isOwnStrip := d.strip != nil && d.strip.visible && c.DownTop == d.strip.hwnd
	if c.DownTop != 0 && !isOwnStrip && !winapi.IsDesktopWindow(c.DownTop) && !c.DownTopRect.Empty() {
		fullOverlay := c.DownTopRect.Left <= mon.Monitor.Left && c.DownTopRect.Top <= mon.Monitor.Top &&
			c.DownTopRect.Right >= mon.Monitor.Right && c.DownTopRect.Bottom >= mon.Monitor.Bottom
		if !fullOverlay && c.DownTopRect.Contains(c.DownPt) {
			traceClick("reject pt=%v: mouse-down hit sub-monitor window %#x rect=%v", c.UpPt, c.DownTop, c.DownTopRect)
			return false, false
		}
	}
	inStripDown := d.strip != nil && ((d.strip.visible && d.strip.rect.Contains(c.DownPt)) || (!d.strip.reserveRect.Empty() && d.strip.reserveRect.Contains(c.DownPt)))
	inStripUp := d.strip != nil && ((d.strip.visible && d.strip.rect.Contains(c.UpPt)) || (!d.strip.reserveRect.Empty() && d.strip.reserveRect.Contains(c.UpPt)))
	if (!mon.Work.Contains(c.DownPt) && !inStripDown) || (!mon.Work.Contains(c.UpPt) && !inStripUp) {
		traceClick("reject pt=%v: outside work=%v strip=%v", c.UpPt, mon.Work, d.strip != nil)
		return false, false
	}
	if winapi.IsTaskbar(c.DownTop) || winapi.IsTaskbar(c.UpTop) ||
		winapi.PointOnTaskbar(c.DownPt) || winapi.PointOnTaskbar(c.UpPt) {
		traceClick("reject pt=%v: taskbar", c.UpPt)
		return false, false
	}
	if a.pointHitsOwnChrome(d, c.DownPt) || a.pointHitsOwnChrome(d, c.UpPt) {
		traceClick("reject pt=%v: own chrome", c.UpPt)
		return false, false
	}
	a.windows = a.cat.Windows()
	// Universal rule 1: if foreground at mouse-down belonged to an unlisted
	// floating tool/drawer (such as ClipboardWin, uTools, Listary, Win+V, or a
	// third-party popup), clicking outside it is only meant to dismiss that
	// drawer, never to toggle Stage Manager's windows.
	if c.DownFg != 0 {
		fgRoot := catalog.RootOwner(c.DownFg)
		if fgRoot != 0 &&
			!winapi.IsDesktopWindow(c.DownFg) && !winapi.IsDesktopWindow(fgRoot) &&
			!winapi.IsTaskbar(c.DownFg) && !winapi.IsTaskbar(fgRoot) &&
			!isOwnProcessWindow(fgRoot) {
			if _, listed := a.listed(fgRoot); !listed && winapi.ClassName(fgRoot) != "Ghost" {
				traceClick("reject pt=%v: mouse-down foreground was unlisted tool/drawer %#x %q class=%q",
					c.UpPt, fgRoot, winapi.Title(fgRoot), winapi.ClassName(fgRoot))
				return false, false
			}
			fgTop := winapi.Root(c.DownFg)
			if fgTop != 0 && fgTop != fgRoot &&
				(winapi.Style(fgRoot)&winapi.WsDisabled != 0 || winapi.ClassName(fgTop) == "#32770") {
				traceClick("reject pt=%v: active modal dialog %#x on owner %#x", c.UpPt, fgTop, fgRoot)
				return false, false
			}
		}
	}
	if a.pointHitsVisibleWindow(c.DownPt) || a.pointHitsVisibleWindow(c.UpPt) {
		traceClick("reject pt=%v: hit catalog window", c.UpPt)
		return false, false
	}
	fgRoot := catalog.RootOwner(winapi.Foreground())
	for _, h := range a.cat.Movable() {
		if a.park != nil && (a.park.IsParked(h) || a.park.IsParked(catalog.RootOwner(h))) {
			continue
		}
		// Skip unfocused topmost full-monitor overlays (e.g. remote/screen overlays).
		if h != fgRoot && winapi.ExStyle(h)&winapi.WsExTopmost != 0 && winapi.IsFullscreenOn(h, mon.Monitor) {
			continue
		}
		r := winapi.FrameBounds(h)
		if r.Contains(c.DownPt) || r.Contains(c.UpPt) {
			traceClick("reject pt=%v: hit movable %#x %q class=%q rect=%v", c.UpPt, h, winapi.Title(h), winapi.ClassName(h), r)
			return false, false
		}
	}
	if winapi.PointHitsPopupOrFlyout(c.DownPt, c.UpPt) {
		traceClick("reject pt=%v: popup/flyout", c.UpPt)
		return false, false
	}
	return true, inStripDown || inStripUp
}

// hasVisibleStageOn reports whether display d currently has a visible window
// on its desktop (or a stage heading onto it when HideInactive is enabled).
func (a *App) hasVisibleStageOn(d *display) bool {
	if a.settings.HideInactive {
		return len(a.heading(d)) > 0 || len(a.visibleWindowsOn(d)) > 0
	}
	return len(a.visibleWindowsOn(d)) > 0
}

// restoreSetFor picks the sidebar card to bring back when clicking an empty
// desktop: first the most recently active stage that still has open windows
// (skipping any apps that were closed), else the top waiting card in the strip.
func (a *App) restoreSetFor(d *display) *set {
	if prev := d.model.Previous(); len(prev) > 0 {
		for _, s := range d.sets {
			if !s.staged && slices.ContainsFunc(s.apps, func(g *group) bool { return g.app == prev[0] }) {
				return s
			}
		}
	}
	for _, s := range d.sets {
		if !s.staged && len(s.windows) > 0 {
			return s
		}
	}
	return nil
}

// isTrayClick reports whether a left mouse click landed on a taskbar or system
// tray overflow popup (the notification area).
func isTrayClick(c winapi.DesktopClick) bool {
	return winapi.IsTrayWindow(c.DownTop) || winapi.IsTrayWindow(c.UpTop) ||
		winapi.PointOnTaskbar(c.DownPt) || winapi.PointOnTaskbar(c.UpPt)
}

// onTrayLeftClick notes a left click on the taskbar or tray notification area
// so any parked window woken, toggled, or raised by that click/double-click
// switches cleanly onto the stage.
func (a *App) onTrayLeftClick() {
	a.lastTrayClick = time.Now()
	a.lastExplorerOpen = time.Time{}
	a.trayTopParked = 0
	for _, w := range a.windows {
		if a.park != nil && a.park.IsParked(w.HWND) {
			a.trayTopParked = w.HWND
		}
		break
	}
	if a.trayWakeTimer != nil {
		a.trayWakeTimer.Stop()
	}
	a.trayWakeTimer = after(180*time.Millisecond, a.checkTrayWake)
}

// checkTrayWake handles tray apps (e.g. DingTalk/WeChat) that raise a parked
// window to the top of the Z-order without Windows granting foreground focus.
func (a *App) checkTrayWake() {
	a.trayWakeTimer = nil
	if !a.ready || a.quitting || a.busy() || a.park == nil || time.Since(a.lastTrayClick) > 500*time.Millisecond {
		return
	}
	if fg := catalog.RootOwner(winapi.Foreground()); fg != 0 && a.park.IsParked(fg) {
		a.wakeParkedWindow(fg)
		return
	}
	ws := a.cat.Windows()
	if len(ws) > 0 {
		top := ws[0].HWND
		if a.park.IsParked(top) && top != a.trayTopParked {
			a.wakeParkedWindow(top)
		}
	}
}

// wakeParkedWindow brings a parked window's app onto its display's stage and
// activates it.
func (a *App) wakeParkedWindow(root winapi.HWND) bool {
	if !a.ready || a.quitting || a.busy() || root == 0 || a.park == nil || !a.park.IsParked(root) {
		return false
	}
	a.windows = a.cat.Windows()
	w, ok := a.listed(root)
	if !ok {
		return false
	}
	d := a.displayOf(w)
	if d == nil || !a.managed(d) {
		return false
	}
	if d.model.OnStage(w.App) {
		a.park.Unpark(w.HWND)
		winapi.Activate(w.HWND)
		a.refreshSoon()
		return true
	}
	debugf("tray wake parked %x %q on %s", w.HWND, w.Title, d.mon.Device)
	a.fg.h = 0
	if a.fg.timer != nil {
		a.fg.timer.Stop()
		a.fg.timer = nil
	}
	a.switchStage(d, d.model.Coming(w.App, a.settings.Companion(w.Exe)), w.HWND, true, false)
	return true
}

// onParkedShow switches to a parked window when its app re-shows it (for
// example after clicking/double-clicking its system tray icon).
func (a *App) onParkedShow(h winapi.HWND) {
	if !a.ready || a.quitting || a.park == nil || h == 0 || winapi.Root(h) != h {
		return
	}
	root := catalog.RootOwner(h)
	if root == 0 || !a.park.IsParked(root) {
		return
	}
	if time.Since(a.lastTrayClick) <= 700*time.Millisecond {
		a.wakeParkedWindow(root)
	}
}

const (
	explorerOpenWindow        = 2500 * time.Millisecond
	explorerDoubleClickWindow = 4000 * time.Millisecond
)

func isExplorerWindow(w catalog.Window) bool {
	return settings.ExeName(w.Exe) == "explorer"
}

func (a *App) stageHasExplorer(d *display) bool {
	if d == nil {
		return false
	}
	for _, g := range d.onStage {
		if len(g.windows) > 0 && isExplorerWindow(g.front()) {
			return true
		}
	}
	return false
}

func (a *App) noteExplorerClick(c winapi.DesktopClick) {
	if c.DownTop != 0 {
		root := catalog.RootOwner(c.DownTop)
		if w, ok := a.listed(root); ok && isExplorerWindow(w) {
			if a.explorerClicks.count(c.UpPt, c.Time, winapi.DoubleClickTime()) == 2 {
				a.lastExplorerOpen = time.Now()
			}
			return
		}
	}
	a.explorerClicks.reset()
}

// shouldJoinExplorer reports whether a foreground switch to w should join File
// Explorer on display d's stage rather than tucking Explorer away—so opening
// videos, images, or documents from Explorer keeps the folder ready underneath.
func (a *App) shouldJoinExplorer(d *display, w catalog.Window, now time.Time) bool {
	if !a.settings.KeepExplorerOnOpen || !a.settings.HideInactive || d == nil || isExplorerWindow(w) || !a.stageHasExplorer(d) {
		return false
	}
	if !a.lastTrayClick.IsZero() && now.Sub(a.lastTrayClick) <= 1500*time.Millisecond {
		return false
	}
	if !a.lastExplorerOpen.IsZero() && now.Sub(a.lastExplorerOpen) <= explorerDoubleClickWindow {
		return true
	}
	at, ok := a.seen[w.HWND]
	return !ok || now.Sub(at) <= explorerOpenWindow
}

// onDesktopClick handles a non-drag left click from the mouse hook, toggling
// between clearing visible windows to reveal the desktop and restoring the
// most recent surviving window when the desktop is already empty.
func (a *App) onDesktopClick(c winapi.DesktopClick) {
	if !a.ready || a.quitting || a.hold == holdOverview {
		traceClick("skip pt=%v: ready=%v quitting=%v on=%v hold=%v", c.UpPt, a.ready, a.quitting, a.settings.ClickDesktopClears, a.hold)
		a.desktopClicks.reset()
		return
	}
	if isTrayClick(c) {
		a.desktopClicks.reset()
		a.explorerClicks.reset()
		if a.settings.HideInactive {
			a.onTrayLeftClick()
		}
		return
	}
	if a.settings.HideInactive && a.settings.KeepExplorerOnOpen {
		a.noteExplorerClick(c)
	}
	if !a.settings.ClickDesktopClears {
		a.desktopClicks.reset()
		return
	}
	d := a.displayByHandle(winapi.MonitorFromPoint(c.UpPt))
	if d == nil || !a.managed(d) {
		traceClick("skip pt=%v: unmanaged display", c.UpPt)
		a.desktopClicks.reset()
		return
	}
	blank, onStrip := a.classifyBlankClick(d, c)
	if !blank {
		a.desktopClicks.reset()
		return
	}
	clicks := 1
	if a.settings.ClickDesktopMode == settings.DesktopClickDouble {
		clicks = a.desktopClicks.count(c.UpPt, c.Time, winapi.DoubleClickTime())
		if !desktopClickMatches(a.settings.ClickDesktopMode, clicks) {
			traceClick("wait pt=%v: clicks=%d mode=%s", c.UpPt, clicks, a.settings.ClickDesktopMode)
			return
		}
	}
	if time.Since(a.lastDesktopToggle) < desktopToggleCooldown {
		traceClick("cooldown pt=%v: elapsed=%v", c.UpPt, time.Since(a.lastDesktopToggle))
		return
	}
	overlays := a.snapshotTransientOverlays()
	pt := c.UpPt
	runAfterVerify := func(action func(), tag string) {
		go func() {
			t0 := time.Now()
			if winapi.IsDesktopIconAt(pt) {
				traceClick("ignore-%s pt=%v: desktop icon", tag, pt)
				return
			}
			// Universal rule 2: give non-activating drawers/popups ~45ms from
			// button-up to hide or begin sliding away; if any did, this click
			// just dismissed an overlay and must leave stages untouched.
			if len(overlays) > 0 {
				if rem := 45*time.Millisecond - time.Since(t0); rem > 0 {
					time.Sleep(rem)
				}
			}
			post(func() {
				if dismissed := anyTransientOverlayDismissedOrMoved(overlays); dismissed != 0 {
					traceClick("ignore-%s pt=%v: click dismissed/moved overlay %#x %q class=%q",
						tag, pt, dismissed, winapi.Title(dismissed), winapi.ClassName(dismissed))
					return
				}
				action()
			})
		}()
	}

	hasVisible := a.hasVisibleStageOn(d)
	if !hasVisible {
		if !a.settings.ClickDesktopRestores {
			traceClick("noop pt=%v: desktop empty and restore disabled", c.UpPt)
			return
		}
		a.arrange(d, a.groupsOf(d), time.Now())
		if a.restoreSetFor(d) == nil {
			traceClick("noop pt=%v: desktop empty and no open windows to restore", c.UpPt)
			return
		}
		traceClick("accept-restore pt=%v: clicks=%d onStrip=%v", c.UpPt, clicks, onStrip)
		runAfterVerify(func() { a.restoreDisplayDesktop(d) }, "restore")
		return
	}
	traceClick("accept-clear pt=%v: clicks=%d onStrip=%v hideInactive=%v", c.UpPt, clicks, onStrip, a.settings.HideInactive)
	runAfterVerify(func() { a.clearDisplayDesktop(d) }, "clear")
}

// clearDisplayDesktop clears display d to reveal its desktop after a verified
// click on blank space outside visible windows.
func (a *App) clearDisplayDesktop(d *display) {
	if !a.ready || !a.live(d) || !a.settings.ClickDesktopClears || a.hold == holdOverview {
		return
	}
	debugf("desktop click on %s: clearing desktop (hideInactive=%v)", d.mon.Device, a.settings.HideInactive)
	now := time.Now()
	a.lastDesktopToggle = now
	a.desktopClicks.reset()
	a.desktopHoldUntil = now.Add(desktopClearHold)
	a.minimizeGuardUntil = now.Add(desktopClearHold)
	a.cancelPendingForeground()
	if a.settings.HideInactive {
		if len(a.heading(d)) > 0 || len(a.visibleWindowsOn(d)) > 0 {
			a.switchStage(d, nil, 0, false, false)
			if fg := catalog.RootOwner(winapi.Foreground()); fg != 0 && !winapi.IsDesktopWindow(fg) && !winapi.IsTaskbar(fg) {
				winapi.FocusDesktopShell()
			}
		}
		return
	}
	a.minimizeDisplayWindows(d, true)
}

// restoreDisplayDesktop restores the most recent surviving stage on display d
// when the user clicks blank space on an empty desktop.
func (a *App) restoreDisplayDesktop(d *display) {
	if !a.ready || !a.live(d) || !a.settings.ClickDesktopClears || !a.settings.ClickDesktopRestores || a.hold == holdOverview {
		return
	}
	a.windows = a.cat.Windows()
	if a.hasVisibleStageOn(d) {
		return
	}
	a.arrange(d, a.groupsOf(d), time.Now())
	s := a.restoreSetFor(d)
	if s == nil {
		return
	}
	debugf("desktop click on %s: restoring %q (hideInactive=%v)", d.mon.Device, s.title(), a.settings.HideInactive)
	a.lastDesktopToggle = time.Now()
	a.desktopClicks.reset()
	a.desktopHoldUntil = time.Time{}
	a.minimizeGuardUntil = time.Time{}
	if a.settings.HideInactive {
		a.pick(d, s)
		return
	}
	for i := len(s.windows) - 1; i >= 1; i-- {
		if winapi.IsIconic(s.windows[i].HWND) {
			winapi.ShowNoActivate(s.windows[i].HWND)
		}
	}
	winapi.Activate(s.front().HWND)
	d.model.Switch(s.names(), time.Now())
	a.refreshSoon()
}

// minimizeNext is the stage that takes the place of the set a window of
// app is minimized from (settings.MinimizeToStrip): the stage before it when
// returnPrev is true, else empty so the desktop shows. The grouped apps leave
// as one card. It is nil for an app that is not on the stage.
func minimizeNext(d *display, app string, returnPrev bool) []string {
	if !d.model.OnStage(app) {
		return nil
	}
	if returnPrev {
		if prev := d.model.Previous(); prev != nil {
			return prev
		}
	}
	return []string{}
}

// minimizeMode is what minimizing a window on a stage does, as the
// settings have it. Every rule that depends on it asks minimizeMode, so
// that a mode added, or a setting it hangs on, is one change here.
type minimizeMode uint8

const (
	// minimizeOff: stages are not hidden, or Stage Manager is quitting;
	// a minimize is Windows' alone.
	minimizeOff minimizeMode = iota
	// minimizeNative: the window goes to the taskbar, and the stage
	// changes only if it was the last one on it (settleMinimize).
	minimizeNative
	// minimizeToStrip: the window's stage goes to the strip and the one
	// before comes back (settings.MinimizeToStrip), its minimize button
	// taken (syncMinButton) and its animations off (calmWanted).
	minimizeToStrip
)

func (a *App) minimizeMode() minimizeMode {
	switch {
	case a.quitting || !a.settings.HideInactive:
		return minimizeOff
	case a.settings.MinimizeToStrip:
		return minimizeToStrip
	}
	return minimizeNative
}

type minimizeTarget struct {
	d   *display
	app string
	// root is the window as the catalog lists it.
	root winapi.HWND
	// mode is what the minimize does, as it was when it began: minimizeNative
	// or minimizeToStrip.
	mode     minimizeMode
	step     minimizeStep
	timer    *time.Timer
	watchdog *time.Timer
}

// stop stops the timers that follow t.
func (t *minimizeTarget) stop() {
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	if t.watchdog != nil {
		t.watchdog.Stop()
	}
}

// endMinimize ends the minimize t of window h: its timers stop, and the
// foreground and refreshes it held back go on. A timer that fired as it
// was stopped is already queued; it finds t gone and does nothing (follow).
func (a *App) endMinimize(h winapi.HWND, t *minimizeTarget) {
	t.stop()
	if a.minimizing[h] == t {
		delete(a.minimizing, h)
	}
	a.refreshSoon()
}

// follow runs fn for the minimize t of window h after d, unless t has
// ended or another minimize of h took its place meanwhile.
func (a *App) follow(h winapi.HWND, t *minimizeTarget, d time.Duration, fn func(winapi.HWND, *minimizeTarget)) *time.Timer {
	return after(d, func() {
		if a.minimizing[h] == t {
			fn(h, t)
		}
	})
}

// minimizeStep is where a minimize the app follows is:
//
//	iconic → restoring    (MinimizeToStrip: the stage then goes to the strip)
//	iconic → settling     (native: the window stays on the taskbar)
//
// The window leaves App.minimizing as it ends, or as the watchdog gives up
// on it.
type minimizeStep uint8

const (
	// minimizeIconic waits for Windows to make the window iconic: the
	// start of a minimize is reported before.
	minimizeIconic minimizeStep = iota
	// minimizeRestoring has asked the iconic window back, without
	// activating it, and waits for it to show to park it.
	minimizeRestoring
	// minimizeSettling lets the foreground settle for minimizeSettle, the
	// window left on the taskbar (settleMinimize).
	minimizeSettling
)

// minimizeSettle is how long after a window left to minimize is iconic the
// foreground still is not followed: Windows hands it on as the window
// goes, to the next window down, which may be a parked one, and the event
// can come after the window is seen iconic.
const minimizeSettle = 100 * time.Millisecond

// observe ignores the pre-minimize Start event until Windows has actually
// made the window iconic, then waits for our nonactivating restore.
func (t *minimizeTarget) observe(iconic bool) (restore, done bool) {
	if iconic {
		t.step = minimizeRestoring
		return true, false
	}
	return false, t.step == minimizeRestoring
}

// onMinimizeStart saves the window's identity before the catalog removes it.
func (a *App) onMinimizeStart(h winapi.HWND) {
	mode := a.minimizeMode()
	if !a.ready || mode == minimizeOff || a.park.IsParked(h) || a.minimizing[h] != nil {
		return
	}
	root := catalog.RootOwner(h)
	if w, ok := a.listed(root); ok {
		if d := a.stagedOn(w); d != nil {
			if !a.settings.MinimizeReturnPrevious {
				a.minimizeGuardUntil = time.Now().Add(minimizeGuard)
				if a.fg.h != 0 && a.park.IsParked(catalog.RootOwner(a.fg.h)) {
					a.fg.h = 0
					if a.fg.timer != nil {
						a.fg.timer.Stop()
						a.fg.timer = nil
					}
				}
			}
			t := &minimizeTarget{d: d, app: w.App, root: root, mode: mode}
			a.minimizing[h] = t
			// A crashed/closed window may never report MinimizeEnd. Never
			// leave foreground and refresh processing suppressed indefinitely.
			t.watchdog = a.follow(h, t, minimizeGiveUp, a.endMinimize)
			// Look at once: the sooner it is back, the shorter the moment
			// the stage shows without it.
			t.timer = a.follow(h, t, 0, a.finishMinimize)
		}
		return
	}
}

// minimizeGiveUp is how long a minimize is followed at most. Windows makes
// a window iconic within a frame or two and the app takes the restore as
// fast; one that has done neither by then has closed or hangs.
const minimizeGiveUp = 2 * time.Second

// minimizePoll is how often a minimizing window is looked at until it is
// back: about a frame, as the stage shows without it all that time.
const minimizePoll = 16 * time.Millisecond

// calmWanted reports whether a window should go without DWM's minimize and
// restore animations. A window on a stage that is hidden when inactive
// does not go to the taskbar when minimized: it is brought straight back
// and flies to the strip. Played, the animation shrinks it into the
// taskbar and grows it out again before the flight, a flash. The
// animation has to be off before the minimize begins: by the time the
// minimize is reported, DWM is already playing it.
func (a *App) calmWanted(w catalog.Window) bool {
	if a.minimizeMode() != minimizeToStrip {
		return false
	}
	d := a.displayOf(w)
	return d != nil && a.managed(d) && d.model.OnStage(w.App)
}

// syncCalm turns the animations off for the windows that should go without
// them (calmWanted) and back on for those that no longer should.
func (a *App) syncCalm() {
	want := map[winapi.HWND]bool{}
	for _, w := range a.windows {
		if a.calmWanted(w) {
			want[w.HWND] = true
		}
	}
	for h := range a.calm {
		if !want[h] {
			delete(a.calm, h)
			if winapi.IsWindow(h) {
				winapi.SetTransitionsDisabled(h, false)
			}
		}
	}
	for h := range want {
		if !a.calm[h] {
			a.calm[h] = true
			winapi.SetTransitionsDisabled(h, true)
		}
	}
	a.shareCalm()
}

// shareCalm hands the minimize-button hook a copy of calm.
func (a *App) shareCalm() {
	m := maps.Clone(a.calm)
	a.calmShared.Store(&m)
}

// syncMinButton takes the minimize button of the stage's windows while
// minimizing one sends the stage to the strip (MinimizeToStrip). A window
// minimized from the taskbar or with Win+Down still goes through
// onMinimizeStart.
func (a *App) syncMinButton() {
	want := a.wantsWinDesktop() && a.minimizeMode() == minimizeToStrip
	if want == (a.unhookMinButton != nil) {
		return
	}
	if !want {
		a.unhookMinButton()
		a.unhookMinButton = nil
		a.aim = taskbarAim{}
		return
	}
	calm := func(h winapi.HWND) bool {
		m := a.calmShared.Load()
		return m != nil && (*m)[h]
	}
	unhook, err := winapi.HookMinButton(calm, func(h winapi.HWND) { post(func() { a.minimizeClicked(h) }) })
	if err != nil {
		log.Println("stagebar: taking the minimize button:", err)
		return
	}
	a.unhookMinButton = unhook
}

// minimizeClicked sends the stage the window is on to the strip, as a
// minimize of it does (finishMinimize), but with the window never gone
// from the screen: Windows hides a minimized window at once, and it showed
// again a moment later, to be captured and fly. Here it stays where it is
// until the flight takes it. A window no longer on a stage is minimized,
// as the user asked.
func (a *App) minimizeClicked(h winapi.HWND) {
	if a.ready && a.minimizeMode() == minimizeToStrip && len(a.minimizing) == 0 {
		if w, ok := a.listed(h); ok {
			if d := a.stagedOn(w); d != nil {
				debugf("minimize button %x: stage to the strip", h)
				a.minimizeTo(d, minimizeNext(d, w.App, a.settings.MinimizeReturnPrevious))
				return
			}
		}
	}
	debugf("minimize button %x: minimize", h)
	winapi.Minimize(h)
}

// liven gives a window that came home with its animations off them back,
// unless it is to go without them on the stage (calmWanted): then it is
// left off, not turned on until the next refresh turns it off again.
// livenDelay is how long a window that came home with its animations off
// (calm) waits before they come back: until any DWM transition from its
// flight landing has surely finished, so that it does not fade in as well.
// The same wait as the strip's staying out (landLinger), whose value it is.
const livenDelay = landLinger

// livenLater gives the windows back their animations once one of them
// lands (livenDelay).
func (a *App) livenLater(ws []catalog.Window) {
	after(livenDelay, func() {
		for _, w := range ws {
			a.liven(w)
		}
	})
}

func (a *App) liven(w catalog.Window) {
	switch {
	case !winapi.IsWindow(w.HWND):
	case a.calmWanted(w):
		a.calm[w.HWND] = true
		a.shareCalm()
	case !a.calm[w.HWND]:
		winapi.SetTransitionsDisabled(w.HWND, false)
	}
}

// finishMinimize follows the minimize t of window h until Windows has made
// it iconic, and then, as its mode has it, brings it back to fly to the
// strip or lets it settle on the taskbar.
func (a *App) finishMinimize(h winapi.HWND, t *minimizeTarget) {
	t.timer = nil
	if !a.live(t.d) || !winapi.IsWindow(h) || winapi.IsHung(h) {
		a.endMinimize(h, t)
		return
	}
	iconic := winapi.IsIconic(h)
	if t.mode == minimizeNative {
		if !iconic {
			t.timer = a.follow(h, t, minimizePoll, a.finishMinimize)
			return
		}
		// Iconic, it is followed no more than settleMinimize takes.
		t.watchdog.Stop()
		t.step = minimizeSettling
		t.timer = a.follow(h, t, minimizeSettle, a.settleMinimize)
		return
	}
	restore, done := t.observe(iconic)
	if restore {
		// Post rather than wait for the app's UI thread. Do not activate.
		winapi.ShowNoActivate(h)
	}
	if !done || !winapi.IsWindowVisible(h) {
		t.timer = a.follow(h, t, minimizePoll, a.finishMinimize)
		return
	}
	a.endMinimize(h, t)
	if next := minimizeNext(t.d, t.app, a.settings.MinimizeReturnPrevious); next != nil {
		a.minimizeTo(t.d, next)
	}
}

// minimizeTo switches display d to next for a minimize, the foreground
// Windows handed on meanwhile not followed: the stage that comes back is
// the one to be in, should there be one.
func (a *App) minimizeTo(d *display, next []string) {
	a.fg.h = 0
	if a.fg.timer != nil {
		a.fg.timer.Stop()
		a.fg.timer = nil
	}
	if len(next) == 0 {
		a.desktopHoldUntil = time.Now().Add(desktopClearHold)
		a.minimizeGuardUntil = time.Now().Add(minimizeGuard)
		d.refill = false
	}
	a.switchStage(d, next, 0, len(next) > 0, false)
	if len(next) == 0 {
		winapi.FocusDesktopShell()
	}
}

// settleMinimize ends a minimize left to Windows, as Windows' own: the
// window is on the taskbar. Was it the last on its stage, the stage before
// comes back only when MinimizeReturnPrevious is enabled; otherwise the
// desktop stays clear and foreground is not left on a parked window.
func (a *App) settleMinimize(h winapi.HWND, t *minimizeTarget) {
	if t.step != minimizeSettling {
		return
	}
	t.timer = nil
	a.endMinimize(h, t)
	if !a.live(t.d) {
		return
	}
	a.windows = a.cat.Windows()
	var left []catalog.Window
	for _, w := range a.windows {
		if w.HWND != t.root && !a.hidden(w) && a.displayOf(w) == t.d && t.d.model.OnStage(w.App) {
			left = append(left, w)
		}
	}
	if len(left) == 0 {
		if !a.settings.MinimizeReturnPrevious || time.Now().Before(a.desktopHoldUntil) || catalog.IsDesktop(winapi.Foreground()) {
			a.desktopHoldUntil = time.Now().Add(desktopClearHold)
			a.minimizeGuardUntil = time.Now().Add(minimizeGuard)
			a.fg.h = 0
			if a.fg.timer != nil {
				a.fg.timer.Stop()
				a.fg.timer = nil
			}
			t.d.refill = false
			t.d.model.Switch(nil, time.Now())
			fg := catalog.RootOwner(winapi.Foreground())
			if a.park.IsParked(fg) {
				winapi.FocusDesktopShell()
			}
			a.refreshSoon()
			return
		}
		prev := t.d.model.Previous()
		debugf("minimized %x, last on the stage: back to %v", h, prev)
		if prev != nil {
			a.minimizeTo(t.d, prev)
		}
		return
	}
	fg := catalog.RootOwner(winapi.Foreground())
	debugf("minimized %x, %d left on the stage, foreground %x parked=%v", h, len(left), fg, a.park.IsParked(fg))
	if a.park.IsParked(fg) {
		winapi.Activate(left[0].HWND)
	}
}

// syncWinTab takes Win+Tab from Task View for the overview while the
// settings ask for it and a display has a strip to open it on, and gives
// it back otherwise, and as Stage Manager quits. Task View spreads out
// every window, as the overview does, but knows nothing of the stages and
// strips; the overview is what Mission Control's key is on macOS.
func (a *App) syncWinTab() {
	want := a.settings.WinTab && !a.quitting && slices.ContainsFunc(a.displays, func(d *display) bool { return d.strip != nil })
	if want == (a.unhookWinTab != nil) {
		return
	}
	if !want {
		a.unhookWinTab()
		a.unhookWinTab = nil
		return
	}
	// The hook calls on its own thread; the press comes here.
	unhook, err := winapi.HookWinTab(func() { post(a.winTab) })
	if err != nil {
		log.Println("stagebar: taking Win+Tab:", err)
		return
	}
	a.unhookWinTab = unhook
}

// winTab spreads out the windows of every display at once, as Windows' Task
// View does, or puts them back if they are out, as a second Win+Tab closes
// Task View.
func (a *App) winTab() {
	if a.anyOverview() {
		debugf("win+tab: overviews close")
		a.closeOverviews(nil)
		return
	}
	a.openOverviews(a.displays, time.Now())
}

func (a *App) onWinEvent(event uint32, h winapi.HWND) {
	if a.quitting {
		return
	}
	if len(a.warming) > 0 && (a.warming[h] != (winapi.Rect{}) || a.warming[catalog.RootOwner(h)] != (winapi.Rect{})) {
		return
	}
	switch event {
	case winapi.EventSystemMinimizeStart:
		a.onMinimizeStart(h)
		return
	case winapi.EventSystemMinimizeEnd:
		// MinimizeEnd signals a restore, not completion of a minimize.
		a.refreshSoon()
		return
	case winapi.EventSystemForeground:
		a.onForeground(h)
		return
	case winapi.EventSystemMoveSizeStart:
		a.startDrag(h)
		return
	case winapi.EventObjectCreate:
		if winapi.ClassName(h) == peekClass {
			a.peekStart(h)
		}
		return
	case winapi.EventObjectDestroy:
		if h == a.peek {
			a.peekEnd()
			return
		}
		a.noteClosed(h)
	case winapi.EventObjectShow:
		a.onParkedShow(h)
	case winapi.EventObjectHide:
		a.noteClosed(h)
	case winapi.EventSystemMoveSizeEnd:
		a.windowMoved(h)
	case winapi.EventObjectLocationChange:
		if a.drag != nil && h == a.drag.h {
			a.dragOver()
		}
		// Moves of parked windows are ours. Others only matter for whether
		// an auto-hiding strip is covered.
		if !a.park.IsParked(h) && a.settings.TracksCovered() && a.coverTimer == nil && winapi.Root(h) == h {
			a.coverTimer = after(50*time.Millisecond, a.updateCovered)
		}
		return
	}
	// Destroyed windows can no longer be asked anything: let them through.
	if event != winapi.EventObjectDestroy && winapi.Root(h) != h {
		return
	}
	a.refreshSoon()
}

func (a *App) isListed(h winapi.HWND) bool {
	_, ok := a.listed(h)
	return ok
}

func (a *App) updateCovered() {
	a.coverTimer = nil
	changed := false
	for _, d := range a.displays {
		if c := a.covered(d); c != d.covered {
			d.covered, changed = c, true
		}
	}
	if changed {
		a.redraw()
	}
}

// suppressParkedBounce reports whether a foreground change to root right now is
// Windows' Z-order bounce onto a parked window after a manual minimize or
// desktop clear, rather than an intentional taskbar click.
func (a *App) suppressParkedBounce(root winapi.HWND, now time.Time) bool {
	if root == 0 || !now.Before(a.minimizeGuardUntil) || a.park == nil || !a.park.IsParked(root) {
		return false
	}
	if winapi.IsTaskbar(winapi.WindowFromPoint(winapi.Cursor())) {
		return false
	}
	return true
}

// onForeground follows the user to another window: its app takes the stage.
func (a *App) onForeground(h winapi.HWND) {
	if !a.ready {
		return
	}
	// Windows activates the next window while minimizing the old one. It
	// must not pull a different group back onto the stage mid-restore.
	if len(a.minimizing) > 0 {
		return
	}
	root := catalog.RootOwner(h)
	if a.suppressParkedBounce(root, time.Now()) {
		debugf("foreground %x suppressed: parked bounce after minimize/clear", h)
		a.fg.h = 0
		if a.fg.timer != nil {
			a.fg.timer.Stop()
			a.fg.timer = nil
		}
		winapi.FocusDesktopShell()
		return
	}
	// The window the user left gets a fresh still, for when its app goes.
	// Not when the focus only moves to a popup or dialog of the same app:
	// the app stays, and some apps flash when asked to draw themselves, as
	// JetBrains IDEs do on every Find Usages popup. Should the app go after
	// all, the switch takes the still.
	if prev := a.fg.prev; prev != 0 && prev != h && a.isListed(prev) && !a.park.IsParked(prev) && !sameProcess(prev, h) {
		if s := a.media.still(prev); s == nil || time.Since(s.at) > 1500*time.Millisecond {
			a.media.capture([]winapi.HWND{prev}, false, time.Second, a.redraw)
		}
	}
	a.fg.prev = catalog.RootOwner(h)
	if a.clearWindowFlash(h) || a.settings.StageList {
		// The list of the stage's windows rings the one the user is in, and
		// any taskbar alert badge clears as soon as the user switches to it.
		a.redraw()
	}
	debugf("foreground %x %q at %v iconic=%v parked=%v", h, winapi.ClassName(h), winapi.WindowRect(h), winapi.IsIconic(h), a.park.IsParked(catalog.RootOwner(h)))
	if catalog.IsDesktop(h) || winapi.IsTaskbar(h) {
		// If the user is double-clicking a tray icon and click #1 already
		// activated a parked window, click #2 landing back on the taskbar
		// must not cancel switching to that parked window.
		if winapi.IsTaskbar(h) && a.fg.h != 0 && a.park != nil && a.park.IsParked(catalog.RootOwner(a.fg.h)) {
			return
		}
		// Desktop or taskbar became foreground (Win+D, Show Desktop, FocusDesktopShell,
		// or clicking wallpaper/taskbar). Stop any pending foreground follow or refill
		// so nothing bounces back onto the desktop.
		a.fg.h = 0
		if a.fg.timer != nil {
			a.fg.timer.Stop()
			a.fg.timer = nil
		}
		for _, d := range a.displays {
			d.refill = false
		}
		return
	}
	a.fg.h, a.fg.tries = h, 0
	if a.fg.timer != nil {
		a.fg.timer.Stop()
	}
	a.fg.timer = after(70*time.Millisecond, a.settleForeground)
}

func sameProcess(a, b winapi.HWND) bool {
	pa, _ := winapi.ProcessID(a)
	pb, _ := winapi.ProcessID(b)
	return pa != 0 && pa == pb
}

func (a *App) settleForeground() {
	a.fg.timer = nil
	h := a.fg.h
	// The events come late and out of order: Alt+Tab's switcher reports
	// itself in front once more after the window it switched to. The window
	// in front now is the one to follow.
	if fg := winapi.Foreground(); h != 0 && fg != 0 && fg != h {
		// Keep a pending parked window triggered by a tray click even if
		// click #2 of a double-click momentarily focused the taskbar.
		if !winapi.IsTaskbar(fg) || a.park == nil || !a.park.IsParked(catalog.RootOwner(h)) {
			debugf("foreground %x is %x now", h, fg)
			h, a.fg.h = fg, fg
		}
	}
	if h == 0 || a.busy() || len(a.minimizing) > 0 {
		debugf("foreground %x waits for the %v", h, a.hold)
		return
	}
	root := catalog.RootOwner(h)
	if a.suppressParkedBounce(root, time.Now()) {
		debugf("settled foreground %x suppressed: parked bounce after minimize/clear", h)
		a.fg.h = 0
		winapi.FocusDesktopShell()
		return
	}
	a.windows = a.cat.Windows()
	w, ok := a.listed(root)
	if !ok {
		// New windows often get their title, or show, a moment after
		// they are activated.
		if a.fg.tries++; a.fg.tries < 6 && winapi.IsWindow(h) {
			a.fg.timer = after(70*time.Millisecond, a.settleForeground)
		} else {
			a.fg.h = 0
		}
		return
	}
	a.fg.h = 0
	if d0 := a.displayOf(w); d0 != nil && a.managed(d0) &&
		shouldAutoFitNewWindow(a.seen[w.HWND], time.Now(), a.userDragged[w.HWND], a.drag != nil) {
		if _, moved := a.fitNewOverflowingWindow(&w, a.visibleStagePeers(w.HWND)); moved {
			if idx := slices.IndexFunc(a.windows, func(x catalog.Window) bool { return x.HWND == w.HWND }); idx >= 0 {
				a.windows[idx] = w
			}
		}
	}
	d := a.displayOf(w)
	debugf("foreground settled on %q (%s) hold=%v", w.Title, func() string {
		if d == nil {
			return "no display"
		}
		return d.mon.Device
	}(), a.hold)
	if d == nil || !a.managed(d) {
		return
	}
	if d.model.OnStage(w.App) {
		// The foreground stayed on the stage: whatever closed is over.
		a.closed.d = nil
		if a.park.IsParked(w.HWND) {
			a.park.Unpark(w.HWND)
			a.refreshSoon()
		}
		return
	}
	if a.keepStage() {
		return
	}
	// The app comes with the apps of its set, as on macOS. The system
	// already brought its window up: the stage it leaves fades under it.
	// A companion (or a file opened directly from File Explorer) comes beside
	// the stage instead and leaves it with its windows.
	companion := a.settings.Companion(w.Exe) || a.shouldJoinExplorer(d, w, time.Now())
	a.lastExplorerOpen = time.Time{}
	a.switchStage(d, d.model.Coming(w.App, companion), w.HWND, false, true)
}

// noteClosed remembers a window that closed or hid while on a stage, for
// keepStage. When the last window on a stage closes and MinimizeReturnPrevious
// is off, it also arms minimizeGuardUntil so Windows' Z-order bounce does not
// automatically pop a parked background window over the desktop.
func (a *App) noteClosed(h winapi.HWND) {
	w, ok := a.listed(h)
	if !ok || a.park.IsParked(h) {
		return
	}
	d := a.stagedOn(w)
	if d == nil {
		return
	}
	now := time.Now()
	a.closed.h, a.closed.d, a.closed.at = h, d, now
	if !a.settings.MinimizeReturnPrevious {
		hasOther := false
		for _, ow := range a.windows {
			if ow.HWND != h && !a.hidden(ow) && d.model.OnStage(ow.App) && a.displayOf(ow) == d &&
				winapi.IsWindow(ow.HWND) && winapi.IsWindowVisible(ow.HWND) && !winapi.IsIconic(ow.HWND) {
				hasOther = true
				break
			}
		}
		if !hasOther {
			a.minimizeGuardUntil = now.Add(minimizeGuard)
			if a.fg.h != 0 && a.park.IsParked(catalog.RootOwner(a.fg.h)) {
				a.fg.h = 0
				if a.fg.timer != nil {
					a.fg.timer.Stop()
					a.fg.timer = nil
				}
			}
		}
	}
}

// keepStage keeps the apps on a stage a window just closed on, should
// any of their windows be left there. Windows hands the foreground of a
// closed window to the window activated before it, which may well be one
// parked in the strip, as the windows of the previous stage are; following
// it would send the apps still on the stage away. On macOS closing a
// window leaves the stage to the others on it: the front one of them
// gets the foreground instead.
func (a *App) keepStage() bool {
	c := a.closed
	if c.d == nil || time.Since(c.at) > closeGrace || !a.live(c.d) {
		return false
	}
	// The windows are listed front first.
	for _, w := range a.windows {
		if w.HWND == c.h || a.hidden(w) || !c.d.model.OnStage(w.App) || a.displayOf(w) != c.d {
			continue
		}
		a.closed.d = nil
		debugf("closed %x on %s: the stage keeps %q", c.h, c.d.mon.Device, w.Title)
		winapi.Activate(w.HWND)
		a.refreshSoon()
		return true
	}
	return false
}

// closeGrace is how long after a window closes the foreground is taken to
// have moved because of it: the system activates another at once, and
// settleForeground follows within a few hundred milliseconds.
const closeGrace = time.Second

// startPolling follows the pointer for the strips: revealing a floating
// strip at the screen's edge, and letting clicks through where no card is.
func (a *App) startPolling() {
	a.stopPoll = make(chan struct{})
	poll := timed(a.poll)
	go func() {
		t := time.NewTicker(16 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-a.stopPoll:
				return
			case <-t.C:
				t0 := time.Now()
				mygo.RunOnMain(poll)
				pollStats.add(time.Since(t0))
			}
		}
	}()
}

func (a *App) poll() {
	if a.quitting {
		return
	}
	cur := winapi.Cursor()
	now := time.Now()
	a.watchTaskbar(cur)
	for _, d := range a.displays {
		if d.strip != nil {
			d.strip.poll(cur, now)
		}
	}
	// After the strips: a corner button joined to a strip's panel comes in
	// as the panel does.
	a.watchCorner(cur, now)
}

// pollRate measures how long the pointer poll waits for the main thread,
// in debug runs.
type pollRate struct {
	n         int
	sum, peak time.Duration
	since     time.Time
}

var pollStats pollRate

func (ps *pollRate) add(d time.Duration) {
	if !debugOn {
		return
	}
	ps.n++
	ps.sum += d
	ps.peak = max(ps.peak, d)
	if ps.since.IsZero() {
		ps.since = time.Now()
	}
	if el := time.Since(ps.since); el > 5*time.Second {
		debugf("poll: %.1f/s, wait avg %v, peak %v", float64(ps.n)/el.Seconds(), ps.sum/time.Duration(ps.n), ps.peak)
		*ps = pollRate{since: time.Now()}
	}
}
