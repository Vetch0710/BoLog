package main

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

/**
 * 系统托盘 + 关闭到托盘（v1.1）
 * - 隐藏顶层窗口承载托盘回调消息（Shell_NotifyIconW，legacy 回调 lParam 为鼠标消息）
 * - 子类化主窗口 WndProc：开启托盘时 WM_CLOSE = 隐藏到托盘；托盘菜单「退出」置 quitting 后真正关闭
 * - 托盘图标使用 exe 内嵌图标（资源 ID 1）
 */

const (
	trayCallbackMsg = 0x8001 // WM_APP + 1
	trayIconUID     = 1

	nimAdd    = 0
	nimDelete = 2
	nifMsg    = 0x1
	nifIcon   = 0x2
	nifTip    = 0x4
)

type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	CallbackMessage  uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	TimeoutOrVersion uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type trayWndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HBrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type trayMsg struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       [2]int32
	LPrivate uint32
}

var (
	trayHostWnd   uintptr
	trayMainHwnd  uintptr
	trayIcon      uintptr
	trayEnabled   atomic.Bool
	trayQuitting  atomic.Bool
	trayOldProc   uintptr
	trayCallbacks sync.Once

	// 主窗口关闭前抓取窗口位置（由 main.go 注入）
	onWindowClosing func(hwnd uintptr)
)

func trayProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	if msg == trayCallbackMsg {
		switch lparam {
		case 0x0202, 0x0203: // WM_LBUTTONUP / WM_LBUTTONDBLCLK
			trayShowMain()
		case 0x0205, 0x007B: // WM_RBUTTONUP / WM_CONTEXTMENU
			trayShowMenu(hwnd)
		}
		return 0
	}
	r, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, msg, wparam, lparam)
	return r
}

func traySubclassProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	if msg == 0x0010 { // WM_CLOSE
		if onWindowClosing != nil {
			onWindowClosing(hwnd)
		}
		if trayEnabled.Load() && !trayQuitting.Load() {
			_, _, _ = user32.NewProc("ShowWindow").Call(hwnd, 0) // SW_HIDE
			return 0
		}
	}
	r, _, _ := user32.NewProc("CallWindowProcW").Call(trayOldProc, hwnd, msg, wparam, lparam)
	return r
}

/** 启动托盘隐藏窗口线程（生产环境调用一次） */
func initTray(mainHwnd uintptr) {
	trayMainHwnd = mainHwnd
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		hinst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
		className, _ := windows.UTF16PtrFromString("BoLogTrayHost")
		var cb uintptr
		trayCallbacks.Do(func() {
			cb = syscall.NewCallback(trayProc)
		})
		wc := trayWndClassEx{
			CbSize:        uint32(unsafe.Sizeof(trayWndClassEx{})),
			LpfnWndProc:   cb,
			HInstance:     hinst,
			LpszClassName: className,
		}
		_, _, _ = user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
		// 隐藏顶层窗口（不显示），用于托盘回调与弹出菜单
		hwnd, _, _ := user32.NewProc("CreateWindowExW").Call(
			0, uintptr(unsafe.Pointer(className)), 0, 0, 0, 0, 0, 0, 0, 0, hinst, 0)
		trayHostWnd = hwnd
		// 图标：优先 exe 内嵌图标，失败退回系统默认图标
		icon, _, _ := user32.NewProc("LoadImageW").Call(hinst, 1, 1 /*IMAGE_ICON*/, 16, 16, 0)
		if icon == 0 {
			icon, _, _ = user32.NewProc("LoadIconW").Call(0, 32512 /*IDI_APPLICATION*/)
		}
		trayIcon = icon
		debugLog("tray host=%d icon=%d", trayHostWnd, trayIcon)
		close(ready)
		var msg trayMsg
		for {
			r, _, _ := user32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = user32.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
	}
}

/** 开启 / 关闭托盘图标（由设置实时调用） */
func traySetEnabled(on bool) {
	if trayHostWnd == 0 {
		return
	}
	if on && !trayEnabled.Load() {
		var nid notifyIconData
		nid.CbSize = uint32(unsafe.Sizeof(nid))
		nid.HWnd = trayHostWnd
		nid.UID = trayIconUID
		nid.UFlags = nifMsg | nifIcon | nifTip
		nid.CallbackMessage = trayCallbackMsg
		nid.HIcon = trayIcon
		tip := append(utf16Encode("BoLog · 每日日志"), 0)
		copy(nid.SzTip[:], tip)
		r, _, _ := shell32.NewProc("Shell_NotifyIconW").Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		debugLog("tray add r=%d", r)
		if r != 0 {
			trayEnabled.Store(true)
		}
		return
	}
	if !on && trayEnabled.Load() {
		var nid notifyIconData
		nid.CbSize = uint32(unsafe.Sizeof(nid))
		nid.HWnd = trayHostWnd
		nid.UID = trayIconUID
		r, _, _ := shell32.NewProc("Shell_NotifyIconW").Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
		debugLog("tray delete r=%d", r)
		trayEnabled.Store(false)
	}
}

func trayRemove() {
	if trayEnabled.Load() {
		traySetEnabled(false)
	}
}

func trayShowMain() {
	if trayMainHwnd == 0 {
		return
	}
	popupHide()
	_, _, _ = user32.NewProc("ShowWindow").Call(trayMainHwnd, 9) // SW_RESTORE
	_, _, _ = user32.NewProc("SetForegroundWindow").Call(trayMainHwnd)
}

func trayShowMenu(hwnd uintptr) {
	menu, _, _ := user32.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	openTxt, _ := windows.UTF16PtrFromString("打开 BoLog")
	quitTxt, _ := windows.UTF16PtrFromString("退出 BoLog")
	_, _, _ = user32.NewProc("AppendMenuW").Call(menu, 0, 1, uintptr(unsafe.Pointer(openTxt)))
	_, _, _ = user32.NewProc("AppendMenuW").Call(menu, 0x800 /*MF_SEPARATOR*/, 0, 0)
	_, _, _ = user32.NewProc("AppendMenuW").Call(menu, 0, 2, uintptr(unsafe.Pointer(quitTxt)))
	var pt [2]int32
	_, _, _ = user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = user32.NewProc("SetForegroundWindow").Call(hwnd)
	cmd, _, _ := user32.NewProc("TrackPopupMenu").Call(menu, 0x0100|0x0002, uintptr(pt[0]), uintptr(pt[1]), 0, hwnd, 0)
	_, _, _ = user32.NewProc("PostMessageW").Call(hwnd, 0, 0, 0)
	_, _, _ = user32.NewProc("DestroyMenu").Call(menu)
	switch cmd {
	case 1:
		trayShowMain()
	case 2:
		trayQuit()
	}
}

func trayQuit() {
	trayQuitting.Store(true)
	if trayMainHwnd != 0 {
		_, _, _ = user32.NewProc("PostMessageW").Call(trayMainHwnd, 0x0010 /*WM_CLOSE*/, 0, 0)
	}
}

/** 子类化主窗口，仅用于拦截关闭与退出前抓取窗口位置 */
func installWindowSubclass(hwnd uintptr) {
	sub := syscall.NewCallback(traySubclassProc)
	old, _, _ := user32.NewProc("SetWindowLongPtrW").Call(hwnd, ^uintptr(3) /*GWLP_WNDPROC*/, sub)
	trayOldProc = old
}
