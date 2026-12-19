//go:build windows

// Package catalog finds the application windows Stage Manager arranges and
// tells which app each belongs to.
package catalog

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/e1roy/stage_manager_for_windows/internal/settings"
	"github.com/e1roy/stage_manager_for_windows/internal/winapi"
)

// Window is one application window as it was when listed.
type Window struct {
	HWND  winapi.HWND
	Title string
	// App identifies what goes on and off the stage together: the
	// application, or this window alone when the catalog splits its app.
	App string
	// Program identifies the application, whether or not App does.
	Program string
	Exe     string
	PID     uint32
	// Taskbar identity and custom icon metadata read off the window handle,
	// allowing separate browser profiles/PWAs/fingerprint environments to
	// group and display their badged icons just like the native taskbar.
	AppID       string
	IconRes     string
	DisplayName string
	CustomIcon  uintptr
	// Rect is the window rectangle, invisible resize borders included,
	// and Frame the visible frame DWM draws. For minimized windows, both
	// hold the restored screen rectangle.
	Rect, Frame winapi.Rect
	Foreground  bool
	// Iconic reports that the window is minimized to the taskbar.
	Iconic bool
	// Z is where the window is in the z-order among those listed with it,
	// 0 in front.
	Z int
}

// Split reports whether a window has an App of its own rather than its
// application's.
func (w Window) Split() bool { return w.App != w.Program }

// Unit is what App is for a window of the program prog that has one of
// its own.
func Unit(prog string, h winapi.HWND) string {
	return prog + "#" + strconv.FormatUint(uint64(h), 16)
}

// Aspect is the window's width over its height.
func (w Window) Aspect() float64 {
	if w.Frame.Empty() {
		return 16.0 / 10
	}
	return float64(w.Frame.W()) / float64(w.Frame.H())
}

const (
	applicationFrameClass = "ApplicationFrameWindow"
	coreWindowClass       = "Windows.UI.Core.CoreWindow"
)

var excludedClasses = map[string]bool{
	"Progman":                true,
	"WorkerW":                true,
	"Shell_TrayWnd":          true,
	"Shell_SecondaryTrayWnd": true,
	coreWindowClass:          true,
	// The Start menu, search and the notification center of Windows 11.
	"Windows.UI.Composition.DesktopWindowContentBridge": true,
	"XamlExplorerHostIslandWindow":                      true,
	// DWM proxy window ("<App> (Not Responding)") created for hung apps;
	// listing it creates a duplicate card alongside the real window.
	"Ghost": true,
}

// IsDesktop reports whether a window is the wallpaper.
func IsDesktop(h winapi.HWND) bool {
	c := winapi.ClassName(h)
	return c == "Progman" || c == "WorkerW"
}

type identity struct {
	key, exe string
	pid      uint32
}

type windowProps struct {
	props      winapi.WindowAppProps
	customIcon uintptr
	firstSeen  time.Time
	checkedAt  time.Time
}

// Catalog lists windows and remembers which app each process is.
type Catalog struct {
	self   uint32
	apps   map[uint32]identity
	wprops map[winapi.HWND]windowProps
	filter map[string]bool
	names  map[string]string
	// Splits, when set, tells by its executable whether each window of an
	// app goes on and off the stage on its own.
	Splits func(exe string) bool
	// IncludeMinimized, when set and returning true, keeps minimized windows
	// in Windows() with Iconic=true and their restored rectangle.
	IncludeMinimized func() bool
	// IconicOverride, when set, masks a window that is temporarily restored
	// off-screen for thumbnail warmup so Windows() still treats it as Iconic at
	// its original restored rectangle and Movable() skips it.
	IconicOverride func(h winapi.HWND) (winapi.Rect, bool)
}

// New returns a catalog. STAGEMANAGER_APP_FILTER, a comma-separated list of
// executable names, limits it to those apps, so that a test run leaves
// the developer's own windows alone.
func New() *Catalog {
	c := &Catalog{
		self:   uint32(os.Getpid()),
		apps:   map[uint32]identity{},
		wprops: map[winapi.HWND]windowProps{},
		names:  map[string]string{},
	}
	if f := os.Getenv("STAGEMANAGER_APP_FILTER"); f != "" {
		c.filter = map[string]bool{}
		for _, name := range strings.Split(f, ",") {
			if name = settings.ExeName(name); name != "" {
				c.filter[name] = true
			}
		}
	}
	return c
}

// Windows lists application windows front-most first. Owned windows such
// as dialogs and compact browser extension/OAuth popups are left out so
// they float above their browser without pushing it off the stage.
func (c *Catalog) Windows() []Window {
	fg := winapi.Foreground()
	var out []Window
	var classes []string
	seen := map[uint32]bool{}
	winapi.EnumWindows(func(h winapi.HWND) bool {
		if w, class, ok := c.inspect(h, fg, false); ok {
			out = append(out, w)
			classes = append(classes, class)
			seen[w.PID] = true
		}
		return true
	})
	for pid := range c.apps {
		if !seen[pid] {
			delete(c.apps, pid)
		}
	}
	listed := make(map[winapi.HWND]bool, len(out))
	for _, w := range out {
		listed[w.HWND] = true
	}
	for h := range c.wprops {
		if !listed[h] {
			delete(c.wprops, h)
		}
	}
	cands := make([]popupCandidate, len(out))
	for i, w := range out {
		c := popupCandidate{
			hwnd:        w.HWND,
			pid:         w.PID,
			class:       classes[i],
			appID:       w.AppID,
			displayName: w.DisplayName,
			iconic:      w.Iconic,
		}
		if strings.HasPrefix(c.class, "Chrome_WidgetWin_") {
			c.zoomed = winapi.IsZoomed(w.HWND)
			scale := winapi.MonitorInfo(winapi.MonitorFromRect(w.Frame)).Scale()
			if scale < 1 {
				scale = 1
			}
			c.dipW = float64(w.Frame.W()) / scale
			c.dipH = float64(w.Frame.H()) / scale
		}
		cands[i] = c
	}
	kept := out[:0]
	for i, w := range out {
		if !ownedByListed(w.HWND, listed) && !isBrowserPopup(cands[i], cands) {
			w.Z = len(kept)
			kept = append(kept, w)
		}
	}
	return kept
}

// Movable lists the windows a person moves around: those Windows lists, the
// always-on-top ones the stage leaves floating, and the dialogs they own,
// but no overlays. Bringing windows lost off the desktop back looks here.
func (c *Catalog) Movable() []winapi.HWND {
	fg := winapi.Foreground()
	var out []winapi.HWND
	winapi.EnumWindows(func(h winapi.HWND) bool {
		if _, _, ok := c.inspect(h, fg, true); ok {
			out = append(out, h)
		}
		return true
	})
	return out
}

type popupCandidate struct {
	hwnd        winapi.HWND
	pid         uint32
	class       string
	appID       string
	displayName string
	iconic      bool
	zoomed      bool
	dipW, dipH  float64
}

// isBrowserPopup reports whether c is a compact Chromium extension popout
// (e.g. Bitwarden, MetaMask) or OAuth/login popup spawned alongside another
// window of the same browser process. Excluding it lets the popup float over
// the browser without evicting the browser from the stage or adding a card.
func isBrowserPopup(c popupCandidate, all []popupCandidate) bool {
	if !strings.HasPrefix(c.class, "Chrome_WidgetWin_") || c.pid == 0 || c.iconic || c.zoomed {
		return false
	}
	if strings.Contains(strings.ToLower(c.appID), "_crx_") && c.dipW <= 680 && c.dipH <= 860 {
		for _, o := range all {
			if o.hwnd != c.hwnd && o.pid == c.pid && strings.HasPrefix(o.class, "Chrome_WidgetWin_") {
				return true
			}
		}
		return false
	}
	if c.dipW <= 600 && c.dipH <= 800 {
		for _, o := range all {
			if o.hwnd == c.hwnd || o.pid != c.pid || !strings.HasPrefix(o.class, "Chrome_WidgetWin_") {
				continue
			}
			if o.dipW < 680 {
				continue
			}
			if c.appID == "" || strings.EqualFold(c.appID, o.appID) || c.displayName == "" {
				return true
			}
		}
	}
	return false
}

func ownedByListed(h winapi.HWND, listed map[winapi.HWND]bool) bool {
	o := winapi.Owner(h)
	for i := 0; o != 0 && i < 16; i++ {
		if listed[o] {
			return true
		}
		o = winapi.Owner(o)
	}
	return false
}

// inspect tells whether a window is an application window, and floating
// whether an always-on-top one counts.
func (c *Catalog) inspect(h, fg winapi.HWND, floating bool) (Window, string, bool) {
	if !winapi.IsWindowVisible(h) || winapi.Root(h) != h {
		return Window{}, "", false
	}
	var overrideRect winapi.Rect
	var overridden bool
	if c.IconicOverride != nil {
		overrideRect, overridden = c.IconicOverride(h)
	}
	iconic := overridden || winapi.IsIconic(h)
	// Minimized windows stay out unless IncludeMinimized asks for them, and
	// never count in Movable (floating=true) so offscreen rescue ignores them.
	if iconic && (floating || c.IncludeMinimized == nil || !c.IncludeMinimized()) {
		return Window{}, "", false
	}
	pid, _ := winapi.ProcessID(h)
	if pid == 0 || pid == c.self {
		return Window{}, "", false
	}
	ex := winapi.ExStyle(h)
	appWindow := ex&winapi.WsExAppWindow != 0
	// Some apps show their main window as an owned tool window and opt in
	// with WS_EX_APPWINDOW; genuine tool windows stay out.
	if ex&winapi.WsExToolWindow != 0 && !appWindow {
		return Window{}, "", false
	}
	// Always-on-top utilities float above the stage. Overlays that take no
	// focus never count, nor, floating, ones clicks go through: apps keep
	// some of them off the desktop on purpose.
	overlay := ex&winapi.WsExNoActivate != 0 && !appWindow || floating && ex&winapi.WsExTransparent != 0
	if overlay || !floating && ex&winapi.WsExTopmost != 0 {
		return Window{}, "", false
	}
	if winapi.IsCloaked(h) {
		return Window{}, "", false
	}
	class := winapi.ClassName(h)
	if excludedClasses[class] {
		return Window{}, "", false
	}
	title := strings.TrimSpace(winapi.Title(h))
	if title == "" {
		return Window{}, "", false
	}
	w := Window{HWND: h, Title: title, Foreground: h == fg, Iconic: iconic}
	if iconic {
		r := overrideRect
		ok := overridden
		if !overridden {
			r, _, ok = winapi.RestoredRect(h)
		}
		if !ok || r.W() < 40 || r.H() < 30 {
			return Window{}, "", false
		}
		w.Rect, w.Frame = r, r
	} else {
		w.Rect, w.Frame = winapi.WindowRect(h), winapi.FrameBounds(h)
		if w.Frame.W() < 40 || w.Frame.H() < 30 {
			return Window{}, "", false
		}
	}
	id := c.resolve(h, class, pid)
	if c.filter != nil && !c.filter[settings.ExeName(id.exe)] {
		return Window{}, "", false
	}
	wp := c.propsOf(h, class)
	progKey := id.key
	// Separate browser instances running under distinct main processes (e.g.
	// isolated --user-data-dir fingerprint browser profiles) and windows with
	// distinct taskbar AppUserModelIDs (e.g. Chrome/Edge profiles and PWAs),
	// matching native Windows taskbar grouping.
	if strings.HasPrefix(class, "Chrome_WidgetWin_") && id.pid != 0 {
		progKey += "|pid:" + itoa(id.pid)
	}
	if class != applicationFrameClass && wp.props.AppID != "" {
		progKey += "|appid:" + strings.ToUpper(wp.props.AppID)
	} else if class != applicationFrameClass && wp.props.IconRes != "" {
		progKey += "|iconres:" + strings.ToUpper(wp.props.IconRes)
	}
	w.App, w.Program, w.Exe, w.PID = progKey, progKey, id.exe, id.pid
	w.AppID, w.IconRes, w.DisplayName, w.CustomIcon = wp.props.AppID, wp.props.IconRes, wp.props.DisplayName, wp.customIcon
	if c.Splits != nil && c.Splits(id.exe) {
		w.App = Unit(progKey, h)
	}
	return w, class, true
}

func isBrowserWindowClass(class string) bool {
	return strings.HasPrefix(class, "Chrome_WidgetWin_") || class == "MozillaWindowClass"
}

func (c *Catalog) propsOf(h winapi.HWND, class string) windowProps {
	now := time.Now()
	wp, ok := c.wprops[h]
	if !ok {
		wp.firstSeen = now
	}
	if winapi.IsHung(h) {
		return wp
	}
	age := now.Sub(wp.firstSeen)
	wantIcon := wp.props.IconRes == "" && (isBrowserWindowClass(class) || wp.props.AppID != "")
	incomplete := wp.props.AppID == "" || (wantIcon && wp.customIcon == 0)
	// Poll at most every 500ms during a brand-new window's first 5s while it
	// finishes publishing its taskbar AppID / profile badge icon; once settled,
	// cache for 60s so steady-state refreshes never stall the main thread with
	// repeated COM + WM_GETICON round-trips across every open window.
	refresh := !ok || (incomplete && age < 5*time.Second && now.Sub(wp.checkedAt) >= 500*time.Millisecond) ||
		now.Sub(wp.checkedAt) >= 60*time.Second
	if refresh {
		wp.props = winapi.WindowAppPropsOf(h)
		if wp.props.IconRes == "" && (isBrowserWindowClass(class) || wp.props.AppID != "") {
			wp.customIcon = winapi.CustomWindowIconHandle(h)
		} else {
			wp.customIcon = 0
		}
		wp.checkedAt = now
		c.wprops[h] = wp
	}
	return wp
}

// resolve finds the app of a window. UWP windows are hosted by
// ApplicationFrameHost, and the app is the process of the CoreWindow
// inside; a suspended app has detached it and stays apart.
func (c *Catalog) resolve(h winapi.HWND, class string, pid uint32) identity {
	if class == applicationFrameClass {
		hosted := uint32(0)
		winapi.EnumChildWindows(h, func(child winapi.HWND) bool {
			if winapi.ClassName(child) != coreWindowClass {
				return true
			}
			if p, _ := winapi.ProcessID(child); p != 0 && p != pid {
				hosted = p
				return false
			}
			return true
		})
		if hosted == 0 {
			return identity{key: "frame:" + strings.ToUpper(winapi.Title(h)), pid: pid}
		}
		pid = hosted
	}
	if id, ok := c.apps[pid]; ok {
		return id
	}
	exe := winapi.ProcessPath(pid)
	id := identity{key: strings.ToUpper(exe), exe: exe, pid: pid}
	if exe == "" {
		id.key = "pid:" + itoa(pid)
	}
	c.apps[pid] = id
	return id
}

// Name returns the name to show for an app: the product name of its
// executable, else the executable's name, else a window's title.
func (c *Catalog) Name(w Window) string {
	if w.DisplayName != "" {
		return w.DisplayName
	}
	if w.Exe == "" {
		return w.Title
	}
	if n, ok := c.names[w.Exe]; ok {
		return n
	}
	n := winapi.FileDescription(w.Exe)
	// Packaged apps often describe themselves by their file name; their
	// windows end their titles with the name the user knows ("… - 画图").
	if n == "" || strings.HasSuffix(strings.ToLower(n), ".exe") {
		n = ""
		if i := strings.LastIndex(w.Title, " - "); i >= 0 {
			if t := strings.TrimSpace(w.Title[i+3:]); t != "" && len([]rune(t)) <= 32 {
				n = t
			}
		}
	}
	if n == "" {
		n = strings.TrimSuffix(filepath.Base(w.Exe), filepath.Ext(w.Exe))
	}
	c.names[w.Exe] = n
	return n
}

// OwnedWindows lists the visible windows whose owner chain leads to owner.
func OwnedWindows(owner winapi.HWND) []winapi.HWND {
	var out []winapi.HWND
	winapi.EnumWindows(func(h winapi.HWND) bool {
		if h == owner || !winapi.IsWindowVisible(h) {
			return true
		}
		o := winapi.Owner(h)
		for i := 0; o != 0 && i < 16; i++ {
			if o == owner {
				out = append(out, h)
				break
			}
			o = winapi.Owner(o)
		}
		return true
	})
	return out
}

// ShadowWindow finds the window an app draws owner's shadow in, as apps that
// shape their windows with a region and so get none from DWM do: a layered
// window owned by it, lying around its frame and reaching past each edge by
// the margins in insets. It goes wherever owner goes, parked or not.
func ShadowWindow(owner winapi.HWND) (h winapi.HWND, insets winapi.Rect, ok bool) {
	const reach = 128
	frame := winapi.FrameBounds(owner)
	for _, w := range OwnedWindows(owner) {
		if winapi.Owner(w) != owner || winapi.ExStyle(w)&winapi.WsExLayered == 0 {
			continue
		}
		r := winapi.WindowRect(w)
		in := winapi.Rect{Left: frame.Left - r.Left, Top: frame.Top - r.Top, Right: r.Right - frame.Right, Bottom: r.Bottom - frame.Bottom}
		if min(in.Left, in.Top, in.Right, in.Bottom) >= 1 && max(in.Left, in.Top, in.Right, in.Bottom) <= reach {
			return w, in, true
		}
	}
	return 0, winapi.Rect{}, false
}

// RootOwner walks up visible owners to the window that stands for the app.
func RootOwner(h winapi.HWND) winapi.HWND {
	r := winapi.Root(h)
	if r == 0 {
		r = h
	}
	for i := 0; i < 16; i++ {
		o := winapi.Owner(r)
		if o == 0 || !winapi.IsWindowVisible(o) {
			break
		}
		r = o
	}
	return r
}

func itoa(v uint32) string {
	if v == 0 {
		return "0"
	}
	var b [10]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}
