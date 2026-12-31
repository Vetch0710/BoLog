package main

import (
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

/**
 * 提醒自绘弹框（v1.4）
 * - 独立无边框置顶工具窗口（不抢焦点、不进任务栏 / Alt+Tab），右下角滑入后一直停留
 * - 不自动收起：右上角 × 关闭按钮，或点击卡片任意非关闭区域跳转 BoLog 提醒页
 * - 整张卡片与关闭按钮均为手型光标，关闭按钮鼠标悬停加深
 * - 纯 GDI 绘制，不依赖 Windows 系统通知，不受未签名 / 系统通知设置影响
 */

var gdi32 = windows.NewLazySystemDLL("gdi32.dll")

const (
	popupMsgShow = 0x8002 // WM_APP + 2
	popupMsgHide = 0x8003 // WM_APP + 3

	popupStyle   = 0x80000000 // WS_POPUP
	popupExStyle = 0x00000008 | 0x00000080 | 0x08000000
	// WS_EX_TOPMOST | WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE

	popupDpiBaseW = 340
)

type rect struct {
	Left, Top, Right, Bottom int32
}

type paintStruct struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     rect
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type popupLayout struct {
	title      string
	body       string
	width      int
	height     int
	pad        int
	iconSize   int
	headerH    int
	bodyTop    int
	bodyH      int
	hintTop    int
	hintH      int
	closeLeft  int
	closeTop   int
	closeRight int
	closeBot   int
	scale      float64
	itemIndent int
	lines      []popupLine
}

type popupLine struct {
	text   string
	bullet bool
	y      int
	h      int
}

type popupTrackMouseEvent struct {
	cbSize      uint32
	dwFlags     uint32
	hwndTrack   uintptr
	dwHoverTime uint32
}

var (
	popupOnce    sync.Once
	popupReady   = make(chan struct{})
	popupHwnd    uintptr
	popupMainWnd uintptr

	popupMu         sync.Mutex
	popupTitle      string
	popupBody       string
	popupOnClick    func()
	popupShowing    bool
	popupCur        popupLayout
	popupHoverClose bool
	popupTracked    bool

	popupX      int
	popupY      int
	popupSlide  int
	popupAnimOn bool
)

func popupSetMainHwnd(h uintptr) { popupMainWnd = h }

/** 显示（或替换）提醒弹框：不抢焦点、不自动收起 */
func popupShow(title, body string, onClick func()) bool {
	popupEnsure()
	if popupHwnd == 0 {
		return false
	}
	popupMu.Lock()
	popupTitle = title
	popupBody = body
	if onClick != nil {
		popupOnClick = onClick
	}
	popupMu.Unlock()
	r, _, _ := user32.NewProc("PostMessageW").Call(popupHwnd, popupMsgShow, 0, 0)
	return r != 0
}

/** 提醒气泡出现时播系统提示音（跟随 Windows 声音方案与系统音量；用户可在设置→声音里关闭） */
func popupBeep() {
	if p := user32.NewProc("MessageBeep"); p.Find() == nil {
		_, _, _ = p.Call(0x00000040) // MB_ICONASTERISK
	}
}

/** 立即隐藏弹框（主窗口被手动打开等场景） */
func popupHide() {
	if popupHwnd == 0 {
		return
	}
	_, _, _ = user32.NewProc("PostMessageW").Call(popupHwnd, popupMsgHide, 0, 0)
}

func popupVisible() bool {
	popupMu.Lock()
	defer popupMu.Unlock()
	return popupShowing
}

func popupEnsure() {
	popupOnce.Do(func() {
		go func() {
			runtime.LockOSThread()
			popupThreadMain()
		}()
	})
	select {
	case <-popupReady:
	case <-time.After(2 * time.Second):
	}
}

func popupThreadMain() {
	hinst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	className, _ := windows.UTF16PtrFromString("BoLogReminderPopup")
	cb := syscall.NewCallback(popupProc)
	handCursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32649) // IDC_HAND
	if handCursor == 0 {
		handCursor, _, _ = user32.NewProc("LoadCursorW").Call(0, 32512) // IDC_ARROW 兜底
	}
	wc := trayWndClassEx{
		CbSize:        uint32(unsafe.Sizeof(trayWndClassEx{})),
		Style:         0x00020000, // CS_DROPSHADOW
		LpfnWndProc:   cb,
		HInstance:     hinst,
		HCursor:       handCursor,
		LpszClassName: className,
	}
	_, _, _ = user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
	h, _, _ := user32.NewProc("CreateWindowExW").Call(
		uintptr(popupExStyle), uintptr(unsafe.Pointer(className)), 0, uintptr(popupStyle),
		0, 0, uintptr(popupDpiBaseW), 160, 0, 0, hinst, 0)
	popupHwnd = h
	close(popupReady)
	if h == 0 {
		return
	}
	var msg trayMsg
	for {
		r, _, _ := user32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		_, _, _ = user32.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func popupScale(hwnd uintptr) float64 {
	if p := user32.NewProc("GetDpiForWindow"); p.Find() == nil {
		if v, _, _ := p.Call(hwnd); v > 0 {
			return float64(v) / 96.0
		}
	}
	return 1
}

/** 读取 exe 内嵌的应用图标（资源 ID 与主窗口一致，为 1） */
func popupAppIcon(size int) uintptr {
	if size <= 0 {
		size = 26
	}
	hinst, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	if hinst == 0 {
		return 0
	}
	h, _, _ := user32.NewProc("LoadImageW").Call(hinst, 1, 1 /* IMAGE_ICON */,
		uintptr(size), uintptr(size), 0x8000 /* LR_SHARED */)
	return h
}

func createFont(px int, weight int) uintptr {
	face, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
	h, _, _ := gdi32.NewProc("CreateFontW").Call(
		uintptr(-px), 0, 0, 0, uintptr(weight),
		0, 0, 0, 1, // DEFAULT_CHARSET
		0, 0, 5, 0, // CLEARTYPE_QUALITY
		uintptr(unsafe.Pointer(face)))
	return h
}

func measureTextHeight(hwnd uintptr, text string, px int, width int) int {
	if text == "" {
		return 0
	}
	hdc, _, _ := user32.NewProc("GetDC").Call(hwnd)
	if hdc == 0 {
		return px * 2
	}
	defer user32.NewProc("ReleaseDC").Call(hwnd, hdc)
	font := createFont(px, 400)
	if font == 0 {
		return px * 2
	}
	defer gdi32.NewProc("DeleteObject").Call(font)
	old, _, _ := gdi32.NewProc("SelectObject").Call(hdc, font)
	defer gdi32.NewProc("SelectObject").Call(hdc, old)

	r := rect{0, 0, int32(width), 0}
	wtext, _ := windows.UTF16PtrFromString(text)
	user32.NewProc("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(wtext)), ^uintptr(0),
		uintptr(unsafe.Pointer(&r)), 0x0010|0x0400|0x0800) // WORDBREAK|CALCRECT|NOPREFIX
	h := int(r.Bottom - r.Top)
	if h < px {
		h = px
	}
	return h
}

func popupWorkArea() rect {
	var wa rect
	if popupMainWnd != 0 {
		hmon, _, _ := user32.NewProc("MonitorFromWindow").Call(popupMainWnd, 2) // MONITOR_DEFAULTTONEAREST
		if hmon != 0 {
			type monitorInfo struct {
				cbSize    uint32
				rcMonitor rect
				rcWork    rect
				dwFlags   uint32
			}
			var mi monitorInfo
			mi.cbSize = uint32(unsafe.Sizeof(mi))
			if r, _, _ := user32.NewProc("GetMonitorInfoW").Call(hmon, uintptr(unsafe.Pointer(&mi))); r != 0 {
				return mi.rcWork
			}
		}
	}
	if r, _, _ := user32.NewProc("SystemParametersInfoW").Call(0x0030, 0, uintptr(unsafe.Pointer(&wa)), 0); r == 0 {
		wa = rect{0, 0, 1280, 720}
	}
	return wa
}

func popupApply(hwnd uintptr) {
	popupMu.Lock()
	title, body := popupTitle, popupBody
	popupMu.Unlock()
	if title == "" {
		title = "BoLog 提醒"
	}
	scale := popupScale(hwnd)
	sc := func(v int) int { return int(float64(v)*scale + 0.5) }
	width := sc(popupDpiBaseW)
	pad := sc(20)
	icon := sc(28)
	headerH := sc(28)
	bodyPx := sc(14)
	bodyW := width - 2*pad
	itemIndent := sc(14)
	bodyTop := pad + headerH + sc(12)

	rawLines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	lines := make([]popupLine, 0, len(rawLines))
	curY := bodyTop
	prevBullet := false
	for _, raw := range rawLines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		bullet := strings.HasPrefix(t, "·")
		if bullet {
			t = strings.TrimSpace(strings.TrimPrefix(t, "·"))
		}
		w := bodyW
		if bullet {
			w -= itemIndent
		}
		h := measureTextHeight(hwnd, t, bodyPx, w)
		minH := sc(21)
		if len(lines) > 0 && !bullet {
			minH = sc(19)
		}
		if h < minH {
			h = minH
		}
		if len(lines) > 0 {
			if bullet != prevBullet {
				if bullet {
					curY += sc(9)
				} else {
					curY += sc(7)
				}
			} else if bullet {
				curY += sc(5)
			} else {
				curY += sc(4)
			}
		}
		lines = append(lines, popupLine{text: t, bullet: bullet, y: curY, h: h})
		curY += h
		prevBullet = bullet
	}
	bodyH := curY - bodyTop
	hintTop := curY + sc(12)
	hintH := sc(26)
	height := hintTop + hintH + sc(16)

	popupCur = popupLayout{
		title: title, body: body,
		width: width, height: height,
		pad: pad, iconSize: icon, headerH: headerH,
		itemIndent: itemIndent, lines: lines,
		bodyTop: bodyTop, bodyH: bodyH, hintTop: hintTop, hintH: hintH,
		closeLeft: width - pad - sc(28), closeTop: sc(14),
		closeRight: width - pad, closeBot: sc(14) + sc(26),
		scale: scale,
	}

	rgn, _, _ := gdi32.NewProc("CreateRoundRectRgn").Call(0, 0, uintptr(width+1), uintptr(height+1), uintptr(sc(18)), uintptr(sc(18)))
	if rgn != 0 {
		if r, _, _ := user32.NewProc("SetWindowRgn").Call(hwnd, rgn, 1); r == 0 {
			gdi32.NewProc("DeleteObject").Call(rgn)
		}
	}
	wa := popupWorkArea()
	x := int(wa.Right) - width - sc(12)
	y := int(wa.Bottom) - height - sc(12)
	if x < int(wa.Left) {
		x = int(wa.Left)
	}
	if y < int(wa.Top) {
		y = int(wa.Top)
	}
	popupHoverClose = false
	popupTracked = false
	popupX, popupY, popupSlide, popupAnimOn = x, y, 0, true
	startX := x + sc(24)
	_, _, _ = user32.NewProc("SetWindowPos").Call(hwnd, ^uintptr(0), uintptr(startX), uintptr(y), uintptr(width), uintptr(height),
		0x0010|0x0040) // SWP_NOACTIVATE | SWP_SHOWWINDOW
	_, _, _ = user32.NewProc("ShowWindow").Call(hwnd, 4) // SW_SHOWNOACTIVATE
	_, _, _ = user32.NewProc("InvalidateRect").Call(hwnd, 0, 1)
	user32.NewProc("SetTimer").Call(hwnd, 1, 12, 0)

	popupMu.Lock()
	popupShowing = true
	popupMu.Unlock()
}

func popupSlideStep(hwnd uintptr) {
	if !popupAnimOn {
		return
	}
	popupSlide++
	const steps = 6
	sc := func(v int) int { return int(float64(v)*popupCur.scale + 0.5) }
	remaining := steps - popupSlide
	if remaining < 0 {
		remaining = 0
	}
	curX := popupX + int(float64(sc(24))*float64(remaining)/float64(steps))
	_, _, _ = user32.NewProc("SetWindowPos").Call(hwnd, ^uintptr(0), uintptr(curX), uintptr(popupY),
		uintptr(popupCur.width), uintptr(popupCur.height), 0x0010) // SWP_NOACTIVATE
	if popupSlide >= steps {
		popupAnimOn = false
		user32.NewProc("KillTimer").Call(hwnd, 1)
	}
}

func popupPaint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := user32.NewProc("BeginPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer user32.NewProc("EndPaint").Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	L := popupCur
	if L.width <= 0 {
		return
	}
	sc := func(v int) int { return int(float64(v)*L.scale + 0.5) }

	white, _, _ := gdi32.NewProc("CreateSolidBrush").Call(0x00FFFFFF)
	fill := rect{0, 0, int32(L.width), int32(L.height)}
	user32.NewProc("FillRect").Call(hdc, uintptr(unsafe.Pointer(&fill)), white)
	gdi32.NewProc("DeleteObject").Call(white)

	// 左上 BoLog 应用图标（读取 exe 内嵌图标；失败时退回青绿圆角方块 + 白色 B）
	if appIcon := popupAppIcon(L.iconSize); appIcon != 0 {
		user32.NewProc("DrawIconEx").Call(hdc, uintptr(L.pad), uintptr(L.pad), appIcon,
			uintptr(L.iconSize), uintptr(L.iconSize), 0, 0, 3 /* DI_NORMAL */)
	} else {
		iconBrush, _, _ := gdi32.NewProc("CreateSolidBrush").Call(0x00657A3E) // #3E7A65
		oldBrush, _, _ := gdi32.NewProc("SelectObject").Call(hdc, iconBrush)
		nullPen := gdi32.NewProc("GetStockObject")
		pen, _, _ := nullPen.Call(8) // NULL_PEN
		oldPen, _, _ := gdi32.NewProc("SelectObject").Call(hdc, pen)
		gdi32.NewProc("RoundRect").Call(hdc, uintptr(L.pad), uintptr(L.pad+sc(1)),
			uintptr(L.pad+L.iconSize), uintptr(L.pad+sc(1)+L.iconSize), uintptr(sc(8)), uintptr(sc(8)))
		gdi32.NewProc("SelectObject").Call(hdc, oldPen)
		gdi32.NewProc("SelectObject").Call(hdc, oldBrush)
		gdi32.NewProc("DeleteObject").Call(iconBrush)
		f := createFont(sc(15), 700)
		if f != 0 {
			old, _, _ := gdi32.NewProc("SelectObject").Call(hdc, f)
			gdi32.NewProc("SetBkMode").Call(hdc, 1) // TRANSPARENT
			gdi32.NewProc("SetTextColor").Call(hdc, 0x00FFFFFF)
			txt, _ := windows.UTF16PtrFromString("B")
			r := rect{int32(L.pad), int32(L.pad + sc(1)), int32(L.pad + L.iconSize), int32(L.pad + sc(1) + L.iconSize)}
			user32.NewProc("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0),
				uintptr(unsafe.Pointer(&r)), 0x0001|0x0004|0x0020|0x0800) // CENTER|VCENTER|SINGLELINE|NOPREFIX
			gdi32.NewProc("SelectObject").Call(hdc, old)
			gdi32.NewProc("DeleteObject").Call(f)
		}
	}

	// 标题
	{
		f := createFont(sc(15), 650)
		if f != 0 {
			old, _, _ := gdi32.NewProc("SelectObject").Call(hdc, f)
			gdi32.NewProc("SetBkMode").Call(hdc, 1)
			gdi32.NewProc("SetTextColor").Call(hdc, 0x0023282A) // #2A2823
			txt, _ := windows.UTF16PtrFromString(L.title)
			r := rect{int32(L.pad + L.iconSize + sc(9)), int32(L.pad), int32(L.closeLeft - sc(8)), int32(L.pad + L.headerH)}
			user32.NewProc("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0),
				uintptr(unsafe.Pointer(&r)), 0x0004|0x0020|0x0800) // VCENTER|SINGLELINE|NOPREFIX
			gdi32.NewProc("SelectObject").Call(hdc, old)
			gdi32.NewProc("DeleteObject").Call(f)
		}
	}

	// 关闭按钮（右上 ×；悬停加深）
	{
		bgColor := uintptr(0x00E7EEF1)         // #F1EEE7
		closeTextColor := uintptr(0x005F6A6F) // #6F6A5F
		if popupHoverClose {
			bgColor = 0x00D6E2E8         // #E8E2D6
			closeTextColor = 0x0023282A // #2A2823
		}
		bg, _, _ := gdi32.NewProc("CreateSolidBrush").Call(bgColor)
		oldB, _, _ := gdi32.NewProc("SelectObject").Call(hdc, bg)
		pen, _, _ := gdi32.NewProc("GetStockObject").Call(8)
		oldP, _, _ := gdi32.NewProc("SelectObject").Call(hdc, pen)
		gdi32.NewProc("RoundRect").Call(hdc, uintptr(L.closeLeft), uintptr(L.closeTop),
			uintptr(L.closeRight), uintptr(L.closeBot), uintptr(sc(8)), uintptr(sc(8)))
		gdi32.NewProc("SelectObject").Call(hdc, oldP)
		gdi32.NewProc("SelectObject").Call(hdc, oldB)
		gdi32.NewProc("DeleteObject").Call(bg)
		f := createFont(sc(16), 500)
		if f != 0 {
			old, _, _ := gdi32.NewProc("SelectObject").Call(hdc, f)
			gdi32.NewProc("SetBkMode").Call(hdc, 1)
			gdi32.NewProc("SetTextColor").Call(hdc, closeTextColor)
			txt, _ := windows.UTF16PtrFromString("×")
			r := rect{int32(L.closeLeft), int32(L.closeTop), int32(L.closeRight), int32(L.closeBot)}
			user32.NewProc("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0),
				uintptr(unsafe.Pointer(&r)), 0x0001|0x0004|0x0020|0x0800)
			gdi32.NewProc("SelectObject").Call(hdc, old)
			gdi32.NewProc("DeleteObject").Call(f)
		}
	}

	// 正文：首行是轻量说明，待办条目逐行绘制（前面带小圆点），超出提示用更淡的小字
	{
		fh := createFont(sc(13), 500) // 首行说明
		fi := createFont(sc(14), 500) // 待办条目
		fn := createFont(sc(12), 500) // 超出提示
		if fh != 0 || fi != 0 || fn != 0 {
			gdi32.NewProc("SetBkMode").Call(hdc, 1)
			for i, ln := range L.lines {
				f := fi
				color := uintptr(0x00333B3F) // #3F3B33 柔和深色
				switch {
				case i == 0:
					f = fh
					color = uintptr(0x008B8679) // #8B8679 次要说明
				case !ln.bullet:
					f = fn
					color = uintptr(0x00A8A295) // #A8A295 更淡的提示
				}
				if f == 0 {
					continue
				}
				old, _, _ := gdi32.NewProc("SelectObject").Call(hdc, f)
				gdi32.NewProc("SetTextColor").Call(hdc, color)
				x0 := L.pad
				if ln.bullet {
					d := sc(5)
					cy := ln.y + sc(10)
					brush, _, _ := gdi32.NewProc("CreateSolidBrush").Call(0x00869E5B) // #5B9E86
					oldB, _, _ := gdi32.NewProc("SelectObject").Call(hdc, brush)
					pen, _, _ := gdi32.NewProc("GetStockObject").Call(8) // NULL_PEN
					oldP, _, _ := gdi32.NewProc("SelectObject").Call(hdc, pen)
					gdi32.NewProc("Ellipse").Call(hdc, uintptr(L.pad+sc(2)), uintptr(cy-d/2),
						uintptr(L.pad+sc(2)+d), uintptr(cy-d/2+d))
					gdi32.NewProc("SelectObject").Call(hdc, oldP)
					gdi32.NewProc("SelectObject").Call(hdc, oldB)
					gdi32.NewProc("DeleteObject").Call(brush)
					x0 = L.pad + L.itemIndent
				}
				txt, _ := windows.UTF16PtrFromString(ln.text)
				r := rect{int32(x0), int32(ln.y), int32(L.width - L.pad), int32(ln.y + ln.h)}
				user32.NewProc("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0),
					uintptr(unsafe.Pointer(&r)), 0x0010|0x0800) // WORDBREAK|NOPREFIX
				gdi32.NewProc("SelectObject").Call(hdc, old)
			}
		}
		if fh != 0 {
			gdi32.NewProc("DeleteObject").Call(fh)
		}
		if fi != 0 {
			gdi32.NewProc("DeleteObject").Call(fi)
		}
		if fn != 0 {
			gdi32.NewProc("DeleteObject").Call(fn)
		}
	}

	// 底部：轻量胶囊按钮「查看详情 →」
	{
		bw := sc(104)
		bh := L.hintH
		bx := L.pad
		by := L.hintTop
		bg, _, _ := gdi32.NewProc("CreateSolidBrush").Call(0x00ECF1E7) // #E7F1EC
		oldB, _, _ := gdi32.NewProc("SelectObject").Call(hdc, bg)
		pen, _, _ := gdi32.NewProc("GetStockObject").Call(8) // NULL_PEN
		oldP, _, _ := gdi32.NewProc("SelectObject").Call(hdc, pen)
		gdi32.NewProc("RoundRect").Call(hdc, uintptr(bx), uintptr(by), uintptr(bx+bw), uintptr(by+bh), uintptr(sc(9)), uintptr(sc(9)))
		gdi32.NewProc("SelectObject").Call(hdc, oldP)
		gdi32.NewProc("SelectObject").Call(hdc, oldB)
		gdi32.NewProc("DeleteObject").Call(bg)
		f := createFont(sc(12), 600)
		if f != 0 {
			old, _, _ := gdi32.NewProc("SelectObject").Call(hdc, f)
			gdi32.NewProc("SetBkMode").Call(hdc, 1)
			gdi32.NewProc("SetTextColor").Call(hdc, 0x00657A3E) // #3E7A65
			txt, _ := windows.UTF16PtrFromString("查看详情 →")
			r := rect{int32(bx), int32(by), int32(bx + bw), int32(by + bh)}
			user32.NewProc("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(txt)), ^uintptr(0),
				uintptr(unsafe.Pointer(&r)), 0x0001|0x0004|0x0020|0x0800) // CENTER|VCENTER|SINGLELINE|NOPREFIX
			gdi32.NewProc("SelectObject").Call(hdc, old)
			gdi32.NewProc("DeleteObject").Call(f)
		}
	}
}

func popupHideWindow(hwnd uintptr) {
	user32.NewProc("KillTimer").Call(hwnd, 1)
	popupAnimOn = false
	popupHoverClose = false
	popupTracked = false
	popupMu.Lock()
	popupShowing = false
	popupMu.Unlock()
	user32.NewProc("ShowWindow").Call(hwnd, 0) // SW_HIDE
}

func popupProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	switch msg {
	case 0x000F: // WM_PAINT
		popupPaint(hwnd)
		return 0
	case 0x0020: // WM_SETCURSOR：手型光标，提示整张卡片 / 关闭按钮可点
		if hcur, _, _ := user32.NewProc("LoadCursorW").Call(0, 32649); hcur != 0 {
			user32.NewProc("SetCursor").Call(hcur)
		}
		return 1
	case 0x0084: // WM_NCHITTEST
		return 1 // HTCLIENT
	case 0x0021: // WM_MOUSEACTIVATE
		return 3 // MA_NOACTIVATE
	case 0x0200: // WM_MOUSEMOVE：手型光标 + 关闭按钮悬停高亮 + 跟踪离开
		if hcur, _, _ := user32.NewProc("LoadCursorW").Call(0, 32649); hcur != 0 {
			user32.NewProc("SetCursor").Call(hcur)
		}
		x := int(int16(uint16(lparam & 0xffff)))
		y := int(int16(uint16((lparam >> 16) & 0xffff)))
		L := popupCur
		tol := int(3*L.scale + 0.5)
		overClose := x >= L.closeLeft-tol && x <= L.closeRight+tol && y >= L.closeTop-tol && y <= L.closeBot+tol
		changed := false
		if overClose != popupHoverClose {
			popupHoverClose = overClose
			changed = true
		}
		if !popupTracked {
			var tme popupTrackMouseEvent
			tme.cbSize = uint32(unsafe.Sizeof(tme))
			tme.dwFlags = 0x00000002 // TME_LEAVE
			tme.hwndTrack = hwnd
			user32.NewProc("TrackMouseEvent").Call(uintptr(unsafe.Pointer(&tme)))
			popupTracked = true
		}
		if changed {
			user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
		}
		return 0
	case 0x02A3: // WM_MOUSELEAVE
		popupTracked = false
		if popupHoverClose {
			popupHoverClose = false
			user32.NewProc("InvalidateRect").Call(hwnd, 0, 0)
		}
		return 0
	case 0x0201: // WM_LBUTTONDOWN
		return 0
	case 0x0202: // WM_LBUTTONUP
		x := int(int16(uint16(lparam & 0xffff)))
		y := int(int16(uint16((lparam >> 16) & 0xffff)))
		L := popupCur
		tol := int(3*L.scale + 0.5)
		if x >= L.closeLeft-tol && x <= L.closeRight+tol && y >= L.closeTop-tol && y <= L.closeBot+tol {
			popupHideWindow(hwnd)
			return 0
		}
		popupHideWindow(hwnd)
		popupMu.Lock()
		cb := popupOnClick
		popupMu.Unlock()
		if cb != nil {
			go cb()
		}
		return 0
	case 0x0113: // WM_TIMER
		if wparam == 1 {
			popupSlideStep(hwnd)
		}
		return 0
	case popupMsgShow:
		popupApply(hwnd)
		return 0
	case popupMsgHide:
		popupHideWindow(hwnd)
		return 0
	case 0x0002: // WM_DESTROY
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	r, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, msg, wparam, lparam)
	return r
}
