//go:build windows

package winapi

import (
	"sync"
	"syscall"
	"unsafe"
)

var (
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	ntdll    = syscall.NewLazyDLL("ntdll.dll")

	procRegGetValueW  = advapi32.NewProc("RegGetValueW")
	procRtlGetVersion = ntdll.NewProc("RtlGetVersion")
)

const (
	hkeyCurrentUser  = 0x80000001
	hkeyLocalMachine = 0x80000002
)

// WindowsBuild returns the build number of Windows: 22000 and up is
// Windows 11. RtlGetVersion tells the truth whatever the manifest says.
func WindowsBuild() uint32 { return windowsBuild() }

var windowsBuild = sync.OnceValue(func() uint32 {
	var vi struct {
		size, major, minor, build, platform uint32
		csd                                 [128]uint16
	}
	vi.size = uint32(unsafe.Sizeof(vi))
	procRtlGetVersion.Call(uintptr(unsafe.Pointer(&vi)))
	return vi.build
})

// regDWORD reads a DWORD value, reporting whether there is one.
func regDWORD(root uintptr, path, name string) (uint32, bool) {
	p, _ := syscall.UTF16PtrFromString(path)
	n, _ := syscall.UTF16PtrFromString(name)
	const rrfRtRegDword = 0x10
	var v, size uint32 = 0, 4
	r, _, _ := procRegGetValueW.Call(root, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(n)), rrfRtRegDword, 0,
		uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&size)))
	return v, r == 0
}

// TaskbarCornerFree reports whether the taskbar leaves its bottom-left
// corner empty: on Windows 11, with its buttons centered, as they are
// unless set to the left, and no widgets, which take that corner. On
// Windows 10 the Start button is there.
func TaskbarCornerFree() bool {
	if WindowsBuild() < 22000 {
		return false
	}
	const advanced = `Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced`
	if al, ok := regDWORD(hkeyCurrentUser, advanced, "TaskbarAl"); ok && al == 0 {
		return false
	}
	// Widgets show unless turned off, by the user or by policy.
	if allow, ok := regDWORD(hkeyLocalMachine, `SOFTWARE\Policies\Microsoft\Dsh`, "AllowNewsAndInterests"); ok && allow == 0 {
		return true
	}
	da, ok := regDWORD(hkeyCurrentUser, advanced, "TaskbarDa")
	return ok && da == 0
}

var (
	procFindWindowW      = user32.NewProc("FindWindowW")
	procGetGUIThreadInfo = user32.NewProc("GetGUIThreadInfo")
)

type guiThreadInfo struct {
	Size      uint32
	Flags     uint32
	Active    HWND
	Focus     HWND
	Capture   HWND
	MenuOwner HWND
	MoveSize  HWND
	Caret     HWND
	CaretRect Rect
}

func findVisiblePopup(class string) HWND {
	cls, _ := syscall.UTF16PtrFromString(class)
	r, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	h := HWND(r)
	if h == 0 || !IsWindowVisible(h) || IsCloaked(h) || WindowRect(h).Empty() {
		return 0
	}
	return h
}

// IsPopupOrFlyoutOpenLockFree reports whether any popup menu, dropdown, tray
// hidden-icon overflow panel (^), Start menu, search, or notification/control
// flyout is visibly open right now. It uses only direct Win32 queries without
// mutexes so it is safe to call on the low-level mouse hook thread at
// WM_LBUTTONDOWN before the click dismisses the popup.
func IsPopupOrFlyoutOpenLockFree(downTop HWND) bool {
	const (
		guiInMenuMode     = 0x0004
		guiSystemMenuMode = 0x0008
		guiPopupMenuMode  = 0x0010
	)
	gti := guiThreadInfo{Size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	if boolCall(procGetGUIThreadInfo, 0, uintptr(unsafe.Pointer(&gti))) {
		if gti.Flags&(guiInMenuMode|guiSystemMenuMode|guiPopupMenuMode) != 0 || gti.MenuOwner != 0 {
			return true
		}
	}
	for _, cls := range []string{
		"#32768",
		"TopLevelWindowForOverflowXamlIsland",
		"NotifyIconOverflowWindow",
		"Xaml_WindowedPopupClass",
		"Microsoft.UI.Content.PopupWindowSiteBridge",
		"ComboLBox",
	} {
		if findVisiblePopup(cls) != 0 {
			return true
		}
	}
	isPopupClass := func(c string) bool {
		switch c {
		case "#32768", "ComboLBox", "DropDown", "Xaml_WindowedPopupClass",
			"Microsoft.UI.Content.PopupWindowSiteBridge",
			"TopLevelWindowForOverflowXamlIsland", "NotifyIconOverflowWindow",
			"Shell_InputSwitchTopLevelWindow", "MultitaskingViewFrame", "ControlCenterWindow":
			return true
		}
		return false
	}
	if downTop != 0 && isPopupClass(ClassName(downTop)) {
		return true
	}
	fg := Foreground()
	if fg != 0 {
		for _, h := range []HWND{fg, Root(fg)} {
			if h == 0 {
				continue
			}
			c := ClassName(h)
			if isPopupClass(c) || c == "Windows.UI.Core.CoreWindow" || c == "XamlExplorerHostIslandWindow" {
				if IsWindowVisible(h) && !IsCloaked(h) && !WindowRect(h).Empty() {
					return true
				}
			}
		}
	}
	return false
}

// IsTaskbar reports whether a top-level window is a taskbar: the main
// one, or that of another display.
func IsTaskbar(h HWND) bool {
	c := ClassName(h)
	return c == "Shell_TrayWnd" || c == "Shell_SecondaryTrayWnd"
}

// TaskbarWindow returns the primary taskbar window handle, if present.
func TaskbarWindow() HWND {
	cls, _ := syscall.UTF16PtrFromString("Shell_TrayWnd")
	r, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	return HWND(r)
}

// FocusDesktopShell moves focus off any application window without activating
// the full-screen Progman window (which can trigger ABN_FULLSCREENAPP on
// registered AppBars).
func FocusDesktopShell() {
	if tb := TaskbarWindow(); tb != 0 && IsWindow(tb) {
		Activate(tb)
		return
	}
	if shell := ShellWindow(); shell != 0 {
		Activate(shell)
	}
}

// PointOnTaskbar reports whether screen point p lies inside any visible
// primary or secondary taskbar rectangle, regardless of transparent overlays
// above it.
func PointOnTaskbar(p Point) bool {
	hit := false
	EnumWindows(func(h HWND) bool {
		if !IsWindowVisible(h) || IsCloaked(h) {
			return true
		}
		if IsTaskbar(h) && WindowRect(h).Contains(p) {
			hit = true
			return false
		}
		return true
	})
	return hit
}

// PointHitsPopupOrFlyout reports whether downPt or upPt lies inside a visible
// popup menu, dropdown, or active foreground Windows shell flyout (Start menu,
// search, notification center, tray overflow, switcher).
func PointHitsPopupOrFlyout(downPt, upPt Point) bool {
	fg := Foreground()
	fgRoot := Root(fg)
	hit := false
	EnumWindows(func(h HWND) bool {
		if !IsWindowVisible(h) || IsIconic(h) || IsCloaked(h) {
			return true
		}
		if ExStyle(h)&WsExTransparent != 0 {
			return true
		}
		switch ClassName(h) {
		case "#32768", "ComboLBox", "DropDown", "Xaml_WindowedPopupClass",
			"Microsoft.UI.Content.PopupWindowSiteBridge":
			r := WindowRect(h)
			if r.Contains(downPt) || r.Contains(upPt) {
				hit = true
				return false
			}
		case "Windows.UI.Core.CoreWindow", "XamlExplorerHostIslandWindow",
			"TopLevelWindowForOverflowXamlIsland", "Shell_InputSwitchTopLevelWindow",
			"MultitaskingViewFrame", "ControlCenterWindow":
			if h == fg || h == fgRoot {
				r := WindowRect(h)
				if r.Contains(downPt) || r.Contains(upPt) {
					hit = true
					return false
				}
			}
		}
		return true
	})
	return hit
}

// TaskbarLight reports whether the taskbar is light, as the theme of
// Windows (not that of apps) makes it.
func TaskbarLight() bool {
	v, ok := regDWORD(hkeyCurrentUser, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, "SystemUsesLightTheme")
	return ok && v != 0
}
