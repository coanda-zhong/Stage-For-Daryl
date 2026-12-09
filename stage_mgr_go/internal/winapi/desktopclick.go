//go:build windows

package winapi

import (
	"runtime"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var procGetDoubleClickTime = user32.NewProc("GetDoubleClickTime")

const (
	desktopDragSlop   = 5
	desktopMaxClickMs = 600
)

// DesktopClick is a non-drag left mouse click captured by HookDesktopClick.
type DesktopClick struct {
	DownPt         Point
	UpPt           Point
	Time           uint32
	DownTop        HWND
	DownTopRect    Rect
	DownFg         HWND
	DownDesktopSel int
	DownPopup      bool
	UpTop          HWND
}

// DoubleClickTime returns the system double-click window in milliseconds,
// clamped to a sane range.
func DoubleClickTime() uint32 {
	dbl, _, _ := procGetDoubleClickTime.Call()
	ms := uint32(dbl)
	if ms < 200 || ms > 800 {
		return 500
	}
	return ms
}

// desktopClickGesture turns low-level button down/up events into non-drag
// click events while rejecting drags and long presses. All fields are touched
// only on the hook thread.
type desktopClickGesture struct {
	downValid      bool
	downPt         Point
	downTime       uint32
	downTop        HWND
	downTopRect    Rect
	downFg         HWND
	downDesktopSel int
	downPopup      bool
}

func (g *desktopClickGesture) reset() {
	*g = desktopClickGesture{}
}

func (g *desktopClickGesture) down(pt Point, at uint32, top HWND, topRect Rect, fg HWND, desktopSel int, popup bool) {
	g.downValid = true
	g.downPt = pt
	g.downTime = at
	g.downTop = top
	g.downTopRect = topRect
	g.downFg = fg
	g.downDesktopSel = desktopSel
	g.downPopup = popup
}

func (g *desktopClickGesture) up(pt Point, at uint32, top HWND) (DesktopClick, bool) {
	if !g.downValid {
		return DesktopClick{}, false
	}
	downPt, downTime, downTop, downTopRect, downFg, downDesktopSel, downPopup := g.downPt, g.downTime, g.downTop, g.downTopRect, g.downFg, g.downDesktopSel, g.downPopup
	g.downValid = false
	if abs32(pt.X-downPt.X) > desktopDragSlop || abs32(pt.Y-downPt.Y) > desktopDragSlop {
		return DesktopClick{}, false
	}
	if at >= downTime && at-downTime > desktopMaxClickMs {
		return DesktopClick{}, false
	}
	return DesktopClick{
		DownPt:         downPt,
		UpPt:           pt,
		Time:           at,
		DownTop:        downTop,
		DownTopRect:    downTopRect,
		DownFg:         downFg,
		DownDesktopSel: downDesktopSel,
		DownPopup:      downPopup,
		UpTop:          top,
	}, true
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

var desktopClick struct {
	fn      atomic.Pointer[func(DesktopClick)]
	gesture desktopClickGesture
}

// IsDesktopWindow reports whether h belongs to the shell desktop surface.
func IsDesktopWindow(h HWND) bool {
	if h == 0 {
		return false
	}
	root := Root(h)
	if shell := ShellWindow(); shell != 0 && (h == shell || root == shell) {
		return true
	}
	rc := ClassName(root)
	return rc == "Progman" || rc == "WorkerW"
}

// IsDesktopPoint reports whether the screen point lies on the shell desktop
// surface rather than an application window, the taskbar or the strip.
func IsDesktopPoint(p Point) bool {
	r, _, _ := procWindowFromPoint.Call(uintptr(*(*uint64)(unsafe.Pointer(&p))))
	if r == 0 {
		return false
	}
	return IsDesktopWindow(HWND(r))
}

// IsDesktopIconAt reports whether the screen point hits a desktop icon (or its
// inline rename box) rather than blank wallpaper. It queries UI Automation and
// must be called off the hook and main threads.
func IsDesktopIconAt(p Point) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const coinitMultithreaded = 0x0
	if hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded); int32(hr) < 0 {
		return false
	}
	defer procCoUninitialize.Call()

	clsidCUIAutomation := syscall.GUID{Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201, Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	iidIUIAutomation := syscall.GUID{Data1: 0x30cbe57d, Data2: 0xd9d0, Data3: 0x452a, Data4: [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee}}
	const clsctxInprocServer = 0x1
	var uia *comObject
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&uia))); int32(hr) < 0 || uia == nil {
		return false
	}
	defer uia.release()

	const (
		uiaElementFromPoint      = 7
		elemCurrentControlType   = 21
		elemCurrentBoundingRect  = 43
		uiaEditControlTypeID     = 50004
		uiaListItemControlTypeID = 50007
		maxIconPx                = 320
	)
	var el *comObject
	if uia.call(uiaElementFromPoint, uintptr(*(*uint64)(unsafe.Pointer(&p))), uintptr(unsafe.Pointer(&el))) < 0 || el == nil {
		return false
	}
	defer el.release()
	var ct int32
	if el.call(elemCurrentControlType, uintptr(unsafe.Pointer(&ct))) < 0 {
		return false
	}
	if ct != uiaListItemControlTypeID && ct != uiaEditControlTypeID {
		return false
	}
	var r Rect
	if el.call(elemCurrentBoundingRect, uintptr(unsafe.Pointer(&r))) < 0 {
		return true
	}
	return r.W() > 0 && r.W() <= maxIconPx && r.H() > 0 && r.H() <= maxIconPx && r.Contains(p)
}

var desktopClickCallback = syscall.NewCallback(func(code, wParam uintptr, m *msllHookStruct) uintptr {
	if int32(code) == hcAction && m.Extra != maskTag {
		if fn := desktopClick.fn.Load(); fn != nil {
			switch wParam {
			case wmLButtonDown:
				top := WindowFromPoint(m.Pt)
				var topRect Rect
				if top != 0 && !IsDesktopWindow(top) {
					topRect = WindowRect(top)
				}
				fg := Foreground()
				deskSel := 0
				if fg == 0 || IsDesktopWindow(fg) {
					deskSel = DesktopSelectedCountLockFree()
				}
				desktopClick.gesture.down(m.Pt, m.Time, top, topRect, fg, deskSel, IsPopupOrFlyoutOpenLockFree(top))
			case wmLButtonUp:
				if c, ok := desktopClick.gesture.up(m.Pt, m.Time, WindowFromPoint(m.Pt)); ok {
					(*fn)(c)
				}
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, code, wParam, uintptr(unsafe.Pointer(m)))
	return r
})

// HookDesktopClick observes non-drag left clicks without swallowing them so
// the app can classify clicks on blank wallpaper or blank strip space on the
// main thread. fn runs on the hook thread and must not block.
func HookDesktopClick(fn func(DesktopClick)) (unhook func(), err error) {
	return runHook(whMouseLL, desktopClickCallback, func() {
		desktopClick.gesture.reset()
		desktopClick.fn.Store(&fn)
	}, func() {
		desktopClick.fn.Store(nil)
		desktopClick.gesture.reset()
	})
}
