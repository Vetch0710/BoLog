package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

/** Win32 工具：单实例锁、消息框、打开文件夹、DPI、通用 UTF-16 辅助 */

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	comdlg32 = windows.NewLazySystemDLL("comdlg32.dll")
)

const (
	mbOK        = 0x00000000
	mbIconError = 0x00000010
	mbIconInfo  = 0x00000040
)

var instanceMutex uintptr

/** 单实例：已有实例时返回 false。降级重启的子进程会短暂重试，等旧进程释放锁 */
func acquireSingleInstance() bool {
	attempts := 1
	if os.Getenv("BOLOG_RELAUNCH") == "1" {
		attempts = 40
	}
	name, _ := windows.UTF16PtrFromString("Local\\BoLog.SingleInstance")
	for i := 0; i < attempts; i++ {
		h, _, lastErr := kernel32.NewProc("CreateMutexW").Call(0, 0, uintptr(unsafe.Pointer(name)))
		if h == 0 {
			return true // 创建失败时不阻止启动
		}
		if lastErr == windows.ERROR_ALREADY_EXISTS {
			_, _, _ = kernel32.NewProc("CloseHandle").Call(h)
			if i == attempts-1 {
				return false
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		instanceMutex = h
		return true
	}
	return false
}

func closeHandle(h uintptr) error {
	return windows.CloseHandle(windows.Handle(h))
}

/** 把已在运行的窗口拉到前台 */
func activateExistingWindow() {
	title, _ := windows.UTF16PtrFromString("BoLog")
	hwnd, _, _ := user32.NewProc("FindWindowW").Call(0, uintptr(unsafe.Pointer(title)))
	if hwnd != 0 {
		_, _, _ = user32.NewProc("ShowWindow").Call(hwnd, 9) // SW_RESTORE
		_, _, _ = user32.NewProc("SetForegroundWindow").Call(hwnd)
	}
}

func showMessage(title, text string, flags uint) {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(title)
	_, _, _ = user32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), uintptr(flags))
}

/** 用资源管理器打开目录 */
func openPath(target string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	path, _ := windows.UTF16PtrFromString(target)
	r, _, _ := shell32.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(path)), 0, 0, 1)
	if r <= 32 {
		return fmt.Errorf("无法打开文件夹（错误码 %d）", r)
	}
	return nil
}

/** 进程级 Per-Monitor V2 DPI 感知，避免高分屏模糊（manifest 里也声明了一份） */
func enableDPIAwareness() {
	p := user32.NewProc("SetProcessDpiAwarenessContext")
	if p.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		_, _, _ = p.Call(^uintptr(3))
	}
}

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var folderIDDocuments = guid{
	Data1: 0xFDD39AD0, Data2: 0x238F, Data3: 0x46AF,
	Data4: [8]byte{0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7},
}

/** 文档目录（系统"已知文件夹"），失败时退回 %USERPROFILE%\Documents 或主目录 */
func documentsDir() string {
	var p *uint16
	r, _, _ := shell32.NewProc("SHGetKnownFolderPath").Call(uintptr(unsafe.Pointer(&folderIDDocuments)), 0, 0, uintptr(unsafe.Pointer(&p)))
	if r == 0 && p != nil {
		s := windows.UTF16PtrToString(p)
		_, _, _ = ole32.NewProc("CoTaskMemFree").Call(uintptr(unsafe.Pointer(p)))
		if s != "" {
			return s
		}
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		d := filepath.Join(home, "Documents")
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
		return home
	}
	return "."
}

/** 把 Go 字符串编码成 UTF-16 并以 NUL 结尾（允许字符串内部含 NUL，用于过滤器） */
func utf16z(s string) []uint16 {
	r := utf16Encode(s)
	return append(r, 0)
}

func utf16Encode(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for _, r := range s {
		if r < 0x10000 {
			out = append(out, uint16(r))
		} else {
			r -= 0x10000
			out = append(out, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		}
	}
	return out
}

/** 读主窗口的"正常状态"位置大小（GetWindowPlacement.rcNormalPosition，隐藏 / 最大化时也能拿到正常尺寸） */
func getWindowBounds(hwnd uintptr) (windowRect, bool) {
	var wp struct {
		Length   uint32
		Flags    uint32
		ShowCmd  uint32
		PtMin    [2]int32
		PtMax    [2]int32
		RcNormal [4]int32
	}
	wp.Length = uint32(unsafe.Sizeof(wp))
	r, _, _ := user32.NewProc("GetWindowPlacement").Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	if r == 0 {
		return windowRect{}, false
	}
	wr := windowRect{
		X:      int(wp.RcNormal[0]),
		Y:      int(wp.RcNormal[1]),
		Width:  int(wp.RcNormal[2] - wp.RcNormal[0]),
		Height: int(wp.RcNormal[3] - wp.RcNormal[1]),
	}
	if wr.Width < 400 || wr.Height < 300 {
		return windowRect{}, false
	}
	return wr, true
}

/** 窗口矩形是否仍落在某个显示器上（拔掉副屏后避免窗口消失） */
func windowRectOnScreen(wr windowRect) bool {
	if wr.Width < 400 || wr.Height < 300 || wr.Width > 8000 || wr.Height > 8000 {
		return false
	}
	rect := struct{ Left, Top, Right, Bottom int32 }{int32(wr.X), int32(wr.Y), int32(wr.X + wr.Width), int32(wr.Y + wr.Height)}
	hmon, _, _ := user32.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&rect)), 0) // MONITOR_DEFAULTTONULL
	return hmon != 0
}

func applyWindowBounds(hwnd uintptr, wr windowRect) bool {
	if !windowRectOnScreen(wr) {
		return false
	}
	r, _, _ := user32.NewProc("SetWindowPos").Call(
		hwnd, 0, uintptr(wr.X), uintptr(wr.Y), uintptr(wr.Width), uintptr(wr.Height),
		0x0004|0x0010 /* SWP_NOZORDER|SWP_NOACTIVATE */)
	return r != 0
}
