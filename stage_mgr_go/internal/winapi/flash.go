//go:build windows

package winapi

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	procRegisterClassExW          = user32.NewProc("RegisterClassExW")
	procCreateWindowExW           = user32.NewProc("CreateWindowExW")
	procDestroyWindow             = user32.NewProc("DestroyWindow")
	procDefWindowProcW            = user32.NewProc("DefWindowProcW")
	procTranslateMessage          = user32.NewProc("TranslateMessage")
	procDispatchMessageW          = user32.NewProc("DispatchMessageW")
	procPostQuitMessage           = user32.NewProc("PostQuitMessage")
	procRegisterShellHookWindow   = user32.NewProc("RegisterShellHookWindow")
	procDeregisterShellHookWindow = user32.NewProc("DeregisterShellHookWindow")
)

// wndClassExW mirrors Win32 WNDCLASSEXW (80 bytes on amd64).
type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

const (
	wmDestroy   = 0x0002
	wmClose     = 0x0010
	hshellFlash = 0x8006 // HSHELL_REDRAW | HSHELL_HIGHBIT
)

var shellFlash struct {
	fn              atomic.Pointer[func(HWND)]
	shellHookMsg    atomic.Uint32
	taskbarCreated  atomic.Uint32
	classRegistered sync.Once
	className       *uint16
}

var shellFlashWndProc = syscall.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
	m := uint32(msg)
	if sh := shellFlash.shellHookMsg.Load(); sh != 0 && m == sh {
		if wParam == hshellFlash && lParam != 0 {
			if fn := shellFlash.fn.Load(); fn != nil {
				(*fn)(HWND(lParam))
			}
		}
		return 0
	}
	if tb := shellFlash.taskbarCreated.Load(); tb != 0 && m == tb {
		procRegisterShellHookWindow.Call(hwnd)
		return 0
	}
	switch m {
	case wmClose:
		procDeregisterShellHookWindow.Call(hwnd)
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
})

// HookShellFlash registers a hidden top-level shell-hook window on a dedicated
// OS thread and calls fn whenever Windows broadcasts HSHELL_FLASH (such as
// WeChat, DingTalk, or browser windows flashing on the taskbar). Idle CPU is 0.
func HookShellFlash(fn func(HWND)) (unhook func(), err error) {
	if procRegisterShellHookWindow.Find() != nil {
		return nil, errors.New("RegisterShellHookWindow unavailable")
	}
	type started struct {
		hwnd HWND
		err  error
	}
	ready := make(chan started)
	stopped := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(stopped)

		mod, _, _ := procGetModuleHandleW.Call(0)
		shellFlash.classRegistered.Do(func() {
			cls, _ := syscall.UTF16PtrFromString("StageForDarylShellHook")
			shellFlash.className = cls
			wc := wndClassExW{
				Size:      uint32(unsafe.Sizeof(wndClassExW{})),
				WndProc:   shellFlashWndProc,
				Instance:  mod,
				ClassName: cls,
			}
			procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		})

		shellFlash.shellHookMsg.Store(RegisterWindowMessage("SHELLHOOK"))
		shellFlash.taskbarCreated.Store(RegisterWindowMessage("TaskbarCreated"))
		shellFlash.fn.Store(&fn)

		// RegisterShellHookWindow requires a top-level window (hwndParent == 0),
		// never HWND_MESSAGE, though it stays hidden and never appears on taskbar.
		const wsPopup = 0x80000000
		h, _, e := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(shellFlash.className)),
			0,
			wsPopup,
			0, 0, 0, 0,
			0, 0, mod, 0,
		)
		if h == 0 {
			shellFlash.fn.Store(nil)
			ready <- started{err: e}
			return
		}
		if ok, _, e := procRegisterShellHookWindow.Call(h); ok == 0 {
			procDestroyWindow.Call(h)
			shellFlash.fn.Store(nil)
			ready <- started{err: e}
			return
		}
		ready <- started{hwnd: HWND(h)}

		var m threadMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		shellFlash.fn.Store(nil)
	}()

	s := <-ready
	if s.err != nil {
		return nil, s.err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			shellFlash.fn.Store(nil)
			procPostMessageW.Call(uintptr(s.hwnd), wmClose, 0, 0)
			<-stopped
		})
	}, nil
}
