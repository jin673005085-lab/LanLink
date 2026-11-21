package main

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var user32 = windows.NewLazySystemDLL("user32.dll")
var notifyIcon = windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW")
var postMessage = user32.NewProc("PostMessageW")

const (
	wmClose   = 0x10
	wmDestroy = 0x02
	wmTray    = 0x8001
)

type trayClass struct {
	style                              uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
}

type trayPoint struct{ x, y int32 }
type trayMessage struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	point          trayPoint
	private        uint32
}

type trayIcon struct {
	size                uint32
	window              uintptr
	id, flags, callback uint32
	icon                uintptr
	tip                 [128]uint16
	state, stateMask    uint32
	info                [256]uint16
	version             uint32
	title               [64]uint16
	infoFlags           uint32
	guid                windows.GUID
	balloonIcon         uintptr
}

type trayWindow struct {
	hwnd uintptr
	done chan struct{}
}

func wide(s string) *uint16 { return windows.StringToUTF16Ptr(s) }

func startTray(show, quit func()) (*trayWindow, error) {
	ready := make(chan uintptr, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		var module windows.Handle
		if windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &module) != nil {
			ready <- 0
			return
		}
		icon, _, _ := user32.NewProc("LoadIconW").Call(uintptr(module), 3)
		if icon == 0 {
			icon, _, _ = user32.NewProc("LoadIconW").Call(0, 32512)
		}
		data := trayIcon{id: 1, flags: 7, callback: wmTray, icon: icon}
		data.size = uint32(unsafe.Sizeof(data))
		copy(data.tip[:], windows.StringToUTF16("LanLink"))
		notify := func(op uintptr) bool {
			ok, _, _ := notifyIcon.Call(op, uintptr(unsafe.Pointer(&data)))
			return ok != 0
		}
		// A hidden top-level window also receives Explorer's TaskbarCreated broadcast.
		taskbarCreated, _, _ := user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(wide("TaskbarCreated"))))
		defWindowProc := user32.NewProc("DefWindowProcW")
		destroyWindow := user32.NewProc("DestroyWindow")
		postQuitMessage := user32.NewProc("PostQuitMessage")
		proc := windows.NewCallback(func(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
			switch {
			case msg == wmTray:
				switch l {
				case 0x202: // WM_LBUTTONUP
					go show()
				case 0x205: // WM_RBUTTONUP
					switch trayMenu(hwnd) {
					case 1:
						go show()
					case 2:
						go quit()
					}
				}
				return 0
			case taskbarCreated != 0 && uintptr(msg) == taskbarCreated:
				if data.window != 0 {
					notify(0)
				}
				return 0
			case msg == wmClose:
				notify(2) // NIM_DELETE
				data.window = 0
				destroyWindow.Call(hwnd)
				return 0
			case msg == wmDestroy:
				postQuitMessage.Call(0)
				return 0
			}
			ret, _, _ := defWindowProc.Call(hwnd, uintptr(msg), w, l)
			return ret
		})
		className := wide("LanLink-Tray-v1")
		class := trayClass{proc: proc, instance: uintptr(module), name: className}
		if atom, _, _ := user32.NewProc("RegisterClassW").Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
			ready <- 0
			return
		}
		defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(className)), uintptr(module))
		hwnd, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(className)), 0, 0, 0, 0, 0, 0, 0, 0, uintptr(module), 0)
		runtime.KeepAlive(className)
		if hwnd == 0 {
			ready <- 0
			return
		}
		data.window = hwnd
		if !notify(0) {
			destroyWindow.Call(hwnd)
			ready <- 0
			return
		}
		defer func() {
			if data.window != 0 {
				notify(2)
			}
		}()
		ready <- hwnd
		getMessage := user32.NewProc("GetMessageW")
		dispatch := user32.NewProc("DispatchMessageW")
		var msg trayMessage
		for {
			ret, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			dispatch.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	hwnd := <-ready
	if hwnd == 0 {
		return nil, fmt.Errorf("无法启动 Windows 通知区域图标")
	}
	return &trayWindow{hwnd: hwnd, done: done}, nil
}

func trayMenu(hwnd uintptr) uintptr {
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return 0
	}
	defer user32.NewProc("DestroyMenu").Call(menu)
	appendItem := user32.NewProc("AppendMenuW")
	appendItem.Call(menu, 0, 1, uintptr(unsafe.Pointer(wide("打开 LanLink"))))
	appendItem.Call(menu, 0, 2, uintptr(unsafe.Pointer(wide("退出 LanLink"))))
	var point trayPoint
	if ok, _, _ := user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&point))); ok == 0 {
		return 0
	}
	user32.NewProc("SetForegroundWindow").Call(hwnd)
	chosen, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, 0x0102, uintptr(point.x), uintptr(point.y), 0, hwnd, 0)
	postMessage.Call(hwnd, 0, 0, 0)
	return chosen
}

func (t *trayWindow) close() {
	if t == nil {
		return
	}
	if ok, _, _ := postMessage.Call(t.hwnd, wmClose, 0, 0); ok != 0 {
		<-t.done
	}
}
