package main

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

/**
 * 文件选择对话框（comdlg32 的 GetSaveFileNameW / GetOpenFileNameW）
 * 不依赖额外库；结构体布局与 Win32 OPENFILENAMEW 在 x64 下一致（152 字节）。
 */

type openFileName struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        unsafe.Pointer
	dwReserved        uint32
	flagsEx           uint32
}

const (
	ofnOverwritePrompt = 0x00000002
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnHideReadOnly    = 0x00000004
	ofnExplorer        = 0x00080000
)

var fileFilter = "BoLog 备份 (*.json)\x00*.json\x00所有文件 (*.*)\x00*.*\x00"

func openFileNameSize() uintptr { return unsafe.Sizeof(openFileName{}) }

/** 保存对话框：返回 (路径, 是否确定) */
func showSaveDialog(owner uintptr, title, defaultFullPath string) (string, bool) {
	buf := make([]uint16, 1024)
	init := utf16Encode(defaultFullPath)
	if len(init) >= len(buf) {
		init = init[:len(buf)-1]
	}
	copy(buf, init)

	filter := utf16z(fileFilter)
	titleP := utf16z(title)
	defExt := utf16z("json")
	ofn := openFileName{
		lStructSize:  uint32(unsafe.Sizeof(openFileName{})),
		hwndOwner:    owner,
		lpstrFilter:  &filter[0],
		nFilterIndex: 1,
		lpstrFile:    &buf[0],
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   &titleP[0],
		flags:        ofnOverwritePrompt | ofnNoChangeDir | ofnPathMustExist | ofnHideReadOnly | ofnExplorer,
		lpstrDefExt:  &defExt[0],
	}
	r, _, _ := comdlg32.NewProc("GetSaveFileNameW").Call(uintptr(unsafe.Pointer(&ofn)))
	runtime.KeepAlive(buf)
	runtime.KeepAlive(filter)
	runtime.KeepAlive(titleP)
	runtime.KeepAlive(defExt)
	if r == 0 {
		return "", false
	}
	return windows.UTF16ToString(buf), true
}

/** 打开对话框：返回 (路径, 是否确定) */
func showOpenDialog(owner uintptr, title, initialDir string) (string, bool) {
	buf := make([]uint16, 1024)

	filter := utf16z(fileFilter)
	titleP := utf16z(title)
	dirP := utf16z(initialDir)
	ofn := openFileName{
		lStructSize:     uint32(unsafe.Sizeof(openFileName{})),
		hwndOwner:       owner,
		lpstrFilter:     &filter[0],
		nFilterIndex:    1,
		lpstrFile:       &buf[0],
		nMaxFile:        uint32(len(buf)),
		lpstrInitialDir: &dirP[0],
		lpstrTitle:      &titleP[0],
		flags:           ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir | ofnHideReadOnly | ofnExplorer,
	}
	r, _, _ := comdlg32.NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&ofn)))
	runtime.KeepAlive(buf)
	runtime.KeepAlive(filter)
	runtime.KeepAlive(titleP)
	runtime.KeepAlive(dirP)
	if r == 0 {
		return "", false
	}
	return windows.UTF16ToString(buf), true
}

/** 文件夹选择对话框（SHBrowseForFolderW，兼容旧式对话框，不要求 COM 新样式） */
type browseInfoW struct {
	HwndOwner      uintptr
	PidlRoot       uintptr
	PszDisplayName *uint16
	LpszTitle      *uint16
	UlFlags        uint32
	Lpfn           uintptr
	LParam         uintptr
	IImage         int32
}

func browseInfoSize() uintptr { return unsafe.Sizeof(browseInfoW{}) }

func showFolderDialog(owner uintptr, title, initialDir string) (string, bool) {
	display := make([]uint16, 260)
	titleP := utf16z(title)
	initP := utf16z(initialDir)
	bi := browseInfoW{
		HwndOwner:      owner,
		PszDisplayName: &display[0],
		LpszTitle:      &titleP[0],
		UlFlags:        0x0001 | 0x0010, // BIF_RETURNONLYFSDIRS | BIF_EDITBOX（旧式对话框，不依赖 COM 初始化）
	}
	_ = initP // SHBrowseForFolderW 没有直接的初始目录字段，保留参数
	pidl, _, _ := shell32.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&bi)))
	runtime.KeepAlive(display)
	runtime.KeepAlive(titleP)
	if pidl == 0 {
		return "", false
	}
	buf := make([]uint16, 1024)
	r, _, _ := shell32.NewProc("SHGetPathFromIDListW").Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
	_, _, _ = ole32.NewProc("CoTaskMemFree").Call(pidl)
	runtime.KeepAlive(buf)
	if r == 0 {
		return "", false
	}
	s := windows.UTF16ToString(buf)
	if s == "" {
		return "", false
	}
	return s, true
}
