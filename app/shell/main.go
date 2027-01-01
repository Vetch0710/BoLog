package main

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	webview2 "github.com/jchv/go-webview2"
)

// appVersion 与 cloudEnabled 按构建标签定义：cloud_off.go（默认离线）/ cloud_on.go（-tags cloud）。

/** 离线构建下所有联网绑定的统一兜底响应（不发起任何网络请求） */
func cloudDisabledPayload() map[string]any {
	return map[string]any{"ok": false, "code": "CLOUD_DISABLED", "error": "该功能正在开发中，当前为纯离线本地版，数据仅保存在本机"}
}

/**
 * 降级说明：
 * 个别受限环境（如被安全软件 / 受限令牌托管）下 WebView2 的沙箱渲染进程无法启动，
 * 页面会一直空白。此时自动以 --no-sandbox 重新启动一次自身（并记住这个选择），
 * 正常环境下不会走到这一步。
 */
const noSandboxMarker = ".shell-nosandbox"

/** 页面是否已就绪（前端第一次调用 load 即视为就绪） */
var appReady atomic.Bool

/** 自动更新完成后由更新助手通过环境变量传给新进程的提示（ok:1.5.0 / fail:1.5.0），启动时读一次 */
var updateNotice string

func sandboxDisabledFor(dd dataDirInfo) bool {
	if os.Getenv("BOLOG_NO_SANDBOX") == "1" {
		return true
	}
	if _, err := os.Stat(filepath.Join(dd.Dir, noSandboxMarker)); err == nil {
		return true
	}
	return false
}

/** 在当前进程环境里给 WebView2 追加 --no-sandbox */
func applyNoSandboxEnv() {
	_ = os.Setenv("BOLOG_NO_SANDBOX", "1")
	args := os.Getenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS")
	if !strings.Contains(args, "--no-sandbox") {
		if args != "" {
			args += " "
		}
		_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", args+"--no-sandbox")
	}
}

/** 以 --no-sandbox 重新启动自身（新进程继续用同一个数据目录，并继承调试端口等参数） */
func relaunchWithNoSandbox() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	args := os.Getenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS")
	if !strings.Contains(args, "--no-sandbox") {
		if args != "" {
			args += " "
		}
		args += "--no-sandbox"
	}
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "BOLOG_NO_SANDBOX", "BOLOG_RELAUNCH":
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS="+args,
		"BOLOG_NO_SANDBOX=1",
		"BOLOG_RELAUNCH=1",
	)
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = env
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		debugLog("relaunch failed: %v", err)
		return
	}
	// 释放单实例锁，让新进程能接手（新进程会重试等待锁）
	if instanceMutex != 0 {
		_ = closeHandle(instanceMutex)
		instanceMutex = 0
	}
	os.Exit(0)
}

/** 就绪后：降级模式下把选择记到数据根目录，下次启动直接带 --no-sandbox，不用再等重启 */
func markReady(rootDir string, sandboxDisabled bool) {
	if appReady.Swap(true) {
		return
	}
	if sandboxDisabled {
		_ = os.MkdirAll(rootDir, 0755)
		_ = os.WriteFile(filepath.Join(rootDir, noSandboxMarker), []byte("1"), 0644)
	}
}

func startReadyWatchdog(w webview2.WebView, sandboxDisabled bool) {
	go func() {
		time.Sleep(8 * time.Second)
		if appReady.Load() {
			return
		}
		if !sandboxDisabled {
			debugLog("page not ready after 8s, relaunching with --no-sandbox")
			w.Dispatch(func() { relaunchWithNoSandbox() })
			return
		}
		time.Sleep(10 * time.Second)
		if appReady.Load() {
			return
		}
		w.Dispatch(func() {
			showMessage("BoLog", "界面加载超时。\n\n请关闭后重试；若仍无法使用，请确认系统已安装 Microsoft Edge WebView2 运行时。", mbOK|mbIconError)
		})
	}()
}

func debugOn() bool { return os.Getenv("BOLOG_DEBUG") == "1" }

func debugLog(format string, args ...any) {
	if debugOn() {
		fmt.Fprintf(os.Stderr, "[bolog] "+format+"\n", args...)
	}
}

/*
 * BoLog 外壳（Go + WebView2，轻量替代 Electron）
 * - 窗口 / 系统能力：本文件
 * - 数据读写：storage.go、validate.go（与旧版 storage.js 行为一致，数据格式兼容）
 * - 界面：../src（构建时嵌入，页面逻辑与旧版完全一致）
 */
func main() {
	// 更新助手模式：由旧版自己以 --updater 身份运行（BOLOG_APPLY_UPDATE=1），不进界面
	if runUpdateHelperIfRequested() {
		return
	}
	// 自动更新结果提示（只保留在本进程，避免传给后续子进程）
	updateNotice = os.Getenv("BOLOG_UPDATE_NOTICE")
	if updateNotice != "" {
		_ = os.Unsetenv("BOLOG_UPDATE_NOTICE")
	}
	runtime.LockOSThread()
	enableDPIAwareness()

	// 仅测试 / 多开调试时可用：跳过单实例锁（不影响正式运行）
	if os.Getenv("BOLOG_NO_SINGLE_INSTANCE") != "1" {
		if !acquireSingleInstance() {
			activateExistingWindow()
			return
		}
	}

	dd := resolveDataDir()
	st := newStorage(dd.Dir)
	ps := newPrefsStore(dd.Dir)
	am := newAccountManager(st)
	sm := newSyncManager(st, am)
	ssm := newSessionManager(dd.Dir, st, am, sm)
	ssm.Boot()
	sm.StartAutoSync()
	debugLog("dataRoot=%s activeDir=%s source=%s migratedFrom=%s", dd.Dir, st.dataDir, dd.Source, dd.MigratedFrom)

	testMode := os.Getenv("BOLOG_NO_SINGLE_INSTANCE") == "1"
	sandboxDisabled := sandboxDisabledFor(dd)
	if sandboxDisabled {
		applyNoSandboxEnv()
		debugLog("sandbox disabled mode")
	}

	srv, pageURL, err := startAssetServer()
	if err != nil {
		showMessage("BoLog", "启动失败："+err.Error(), mbOK|mbIconError)
		return
	}
	defer srv.Close()

	// 窗口记忆（E-01）：上次的位置 / 大小仍落在某个显示器内才恢复
	prefs := ps.load()
	startW, startH := 1200, 720
	centerWin := true
	savedWin := prefs.Window
	hasSavedWin := savedWin.Width >= 920 && savedWin.Height >= 620 && windowRectOnScreen(savedWin)
	if hasSavedWin {
		startW, startH = savedWin.Width, savedWin.Height
		centerWin = false
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     debugOn(),
		DataPath:  filepath.Join(dd.Dir, "webview2"),
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  "BoLog",
			Width:  uint(startW),
			Height: uint(startH),
			IconId: 1,
			Center: centerWin,
		},
	})
	if w == nil {
		showMessage("BoLog", "无法打开界面：这台电脑缺少 Microsoft Edge WebView2 运行时。\n\nWindows 11 及更新过的 Windows 10 一般已自带；如缺失，请安装后重试：\nhttps://go.microsoft.com/fwlink/p/?LinkId=2124703", mbOK|mbIconError)
		return
	}
	defer w.Destroy()
	hwnd := uintptr(w.Window())
	appQuitFn = func() {
		trayQuitting.Store(true)
		if hwnd != 0 {
			_, _, _ = user32.NewProc("PostMessageW").Call(hwnd, 0x0010 /*WM_CLOSE*/, 0, 0)
		}
	}

	w.SetSize(920, 620, webview2.HintMin)
	if hasSavedWin {
		applyWindowBounds(hwnd, savedWin)
	}

	// 关闭前记录窗口位置；非测试环境启用托盘宿主的窗口子类化
	if !testMode {
		onWindowClosing = func(h uintptr) {
			if wr, ok := getWindowBounds(h); ok && windowRectOnScreen(wr) {
				debugLog("save window bounds %+v", wr)
				_, _ = ps.update(func(p *appPrefs) { p.Window = wr })
			}
		}
		installWindowSubclass(hwnd)
		initTray(hwnd)
		traySetEnabled(!prefs.TrayDisabled)
	}

	debugLog("window created, binding api...")
	if err := bindAPI(w, st, dd, sandboxDisabled, ps, testMode, am, sm, ssm); err != nil {
		showMessage("BoLog", "初始化失败："+err.Error(), mbOK|mbIconError)
		return
	}
	startReadyWatchdog(w, sandboxDisabled)

	stopBG := make(chan struct{})
	startAutoBackupLoop(st, ps, stopBG)

	debugLog("navigating to %s", pageURL)
	w.Navigate(pageURL)
	w.Run()
	debugLog("main loop exited")
	sm.StopAutoSync()
	close(stopBG)
	if !testMode {
		trayRemove()
	}
	runAutoBackupOnExit(st, ps)
}

/** 把前端需要的能力挂到页面上：window.bolog.*（与旧版 preload 暴露的接口同名同义） */
func bindAPI(w webview2.WebView, st *Storage, dd dataDirInfo, sandboxDisabled bool, ps *prefsStore, testMode bool, am *accountManager, sm *syncManager, ssm *sessionManager) error {
	up := newUpdater(st)
	hwnd := uintptr(w.Window())

	if err := w.Bind("__bolog_load", func() any {
		markReady(dd.Dir, sandboxDisabled)
		res := st.loadData()
		if ok, _ := res["ok"].(bool); ok && dd.MigratedFrom != "" {
			msg := fmt.Sprintf("数据已从旧位置迁移到 %s（%s 的旧文件保留）", st.dataDir, dd.MigratedFrom)
			if prev, _ := res["notice"].(string); prev != "" {
				res["notice"] = prev + "；" + msg
			} else {
				res["notice"] = msg
			}
		}
		return res
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_save", func(state any) any {
		storeMu.Lock()
		res := st.saveData(state)
		storeMu.Unlock()
		if ok, _ := res["ok"].(bool); ok {
			sm.NotifyLocalChange()
		}
		return res
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_replace", func(data any) any {
		storeMu.Lock()
		res := st.replaceData(data)
		storeMu.Unlock()
		if ok, _ := res["ok"].(bool); ok {
			sm.NotifyLocalChange()
		}
		return res
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_reset_data", func(p any) any {
		m := argMap(p)
		opt := resetOptions{}
		opt.Items, _ = m["items"].(bool)
		opt.Reminders, _ = m["reminders"].(bool)
		opt.Recurring, _ = m["recurring"].(bool)
		opt.Categories, _ = m["categories"].(bool)
		storeMu.Lock()
		res := st.ResetData(opt)
		storeMu.Unlock()
		if ok, _ := res["ok"].(bool); ok {
			sm.NotifyLocalChange()
		}
		return res
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_export", func(state any) any {
		chosen, ok := showSaveDialog(hwnd, "导出备份", filepath.Join(documentsDir(), backupFileName(time.Now())))
		if !ok {
			return map[string]any{"ok": true, "canceled": true}
		}
		return st.exportBackup(state, chosen)
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_import", func() any {
		chosen, ok := showOpenDialog(hwnd, "选择备份文件", documentsDir())
		if !ok {
			return map[string]any{"ok": true, "canceled": true}
		}
		return st.readBackupFile(chosen)
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_info", func() any {
		return map[string]any{
			"version":        appVersion,
			"updateNotice":   updateNotice,
			"cloudEnabled":   cloudEnabled,
			"dataDir":        st.dataDir,
			"dataFile":       st.dataFile,
			"dataDirSource":  dd.Source,
			"fallbackReason": dd.FallbackReason,
		}
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_open_data_dir", func() any {
		if err := openPath(st.dataDir); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		return map[string]any{"ok": true}
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_prefs_get", func() any {
		return prefsPayload(ps)
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_save_prefs", func(patch any) any {
		return savePrefsPatch(ps, patch, testMode)
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_pick_backup_dir", func() any {
		cur := ps.load().AutoBackup.Dir
		dir, ok := showFolderDialog(hwnd, "选择自动备份文件夹", cur)
		if !ok {
			return map[string]any{"ok": true, "canceled": true}
		}
		return map[string]any{"ok": true, "dir": dir}
	}); err != nil {
		return err
	}

	if err := w.Bind("__bolog_backup_now", func() any {
		p := ps.load()
		path, err := makeAutoBackup(st, p.AutoBackup.Dir, p.AutoBackup.Keep)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		_, _ = ps.update(func(q *appPrefs) { q.AutoBackup.LastAt = nowMs() })
		return map[string]any{"ok": true, "path": path}
	}); err != nil {
		return err
	}

	popupSetMainHwnd(hwnd)
	if err := w.Bind("__bolog_reminder_popup", func(p any) any {
		m := argMap(p)
		title := strings.TrimSpace(argStr(m, "title"))
		body := strings.TrimSpace(argStr(m, "body"))
		if body == "" {
			return map[string]any{"ok": true, "shown": false, "reason": "empty"}
		}
		if title == "" {
			title = "BoLog 提醒"
		}
		if ps.load().RemindPopupDisabled {
			return map[string]any{"ok": true, "shown": false, "reason": "disabled"}
		}
		if os.Getenv("BOLOG_POPUP_DRYRUN") == "1" {
			return map[string]any{"ok": true, "shown": true, "dryRun": true}
		}
		// 主窗口在前台可见时不弹，只保留应用内卡片 / 角标
		if hwnd != 0 {
			vis, _, _ := user32.NewProc("IsWindowVisible").Call(hwnd)
			icon, _, _ := user32.NewProc("IsIconic").Call(hwnd)
			if vis != 0 && icon == 0 {
				return map[string]any{"ok": true, "shown": false, "reason": "visible"}
			}
		}
		shown := popupShow(title, body, func() {
			trayShowMain()
			w.Dispatch(func() {
				w.Eval("window.__bologOpenReminders && window.__bologOpenReminders();")
			})
		})
		if shown {
			sound := true
			if v, ok := m["sound"].(bool); ok {
				sound = v
			}
			if sound {
				popupBeep()
			}
		}
		return map[string]any{"ok": true, "shown": shown}
	}); err != nil {
		return err
	}
	if err := w.Bind("__bolog_hide_reminder_popup", func() any {
		popupHide()
		return map[string]any{"ok": true}
	}); err != nil {
		return err
	}

	// ---- v2.0：账号 / 云同步（离线可用）/ 资料 ----
	if err := w.Bind("__bolog_auth_state", func() any {
		markReady(dd.Dir, sandboxDisabled)
		return am.statePayload()
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_register_code", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return am.RegisterCode(argStr(m, "email"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_register", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return ssm.Register(argStr(m, "username"), argStr(m, "password"), argStr(m, "email"), argStr(m, "code"), argBool(m, "agree"), argStr(m, "mode"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_login", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return ssm.Login(argStr(m, "identifier"), argStr(m, "password"), argStr(m, "mode"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_relogin", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return ssm.Relogin(argStr(m, "identifier"), argStr(m, "password"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_logout", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return ssm.Logout(argBool(argMap(p), "force"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_forgot", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return am.Forgot(argStr(m, "email"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_auth_reset", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return am.Reset(argStr(m, "email"), argStr(m, "code"), argStr(m, "newPassword"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_account_delete", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return ssm.DeleteAccount(argStr(argMap(p), "password"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_me", func() any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return am.Me()
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_change_username", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return am.ChangeUsername(argStr(m, "username"), argStr(m, "password"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_change_password", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return am.ChangePassword(argStr(m, "oldPassword"), argStr(m, "newPassword"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_email_code", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return am.EmailCode(argStr(argMap(p), "email"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_change_email", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		m := argMap(p)
		return am.ChangeEmail(argStr(m, "email"), argStr(m, "code"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_upload_avatar", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return am.UploadAvatar(argStr(argMap(p), "data"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_remove_avatar", func() any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return am.RemoveAvatar()
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_list_devices", func() any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return am.ListDevices()
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_revoke_device", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return am.RevokeDevice(argStr(argMap(p), "id"))
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_sync_now", func() any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return sm.SyncNow()
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_sync_resolve", func(p any) any {
		if !cloudEnabled {
			return cloudDisabledPayload()
		}
		return sm.Resolve(argStr(argMap(p), "mode"))
	}); err != nil {
		return err
	}
	if err := w.Bind("__bolog_sync_state", func() any { return sm.State() }); err != nil {
		return err
	}
	// 软件更新：纯离线版也会检查更新（只访问更新清单与安装包地址，不上传任何记录）
	if err := w.BindAsync("__bolog_check_update", func() any {
		return up.CheckUpdate()
	}); err != nil {
		return err
	}
	if err := w.Bind("__bolog_update_progress", func() any {
		return updateProg.payload()
	}); err != nil {
		return err
	}
	if err := w.BindAsync("__bolog_install_update", func() any {
		return up.InstallUpdate(os.Getenv("BOLOG_UPDATE_DRY") == "1")
	}); err != nil {
		return err
	}
	if err := w.Bind("__bolog_open_external", func(p any) any {
		return openExternalURL(argStr(argMap(p), "url"))
	}); err != nil {
		return err
	}

	// 在所有 __bolog_* 绑定之后注入，保证 document 创建时它们已存在
	w.Init(`(function(){
  window.bolog = {
    load: function(){ return window.__bolog_load(); },
    save: function(s){ return window.__bolog_save(s); },
    exportBackup: function(s){ return window.__bolog_export(s); },
    importBackup: function(){ return window.__bolog_import(); },
    replaceData: function(d){ return window.__bolog_replace(d); },
    resetData: function(p){ return window.__bolog_reset_data(p); },
    info: function(){ return window.__bolog_info(); },
    openDataDir: function(){ return window.__bolog_open_data_dir(); },
    getPrefs: function(){ return window.__bolog_prefs_get(); },
    savePrefs: function(p){ return window.__bolog_save_prefs(p); },
    pickBackupDir: function(){ return window.__bolog_pick_backup_dir(); },
    backupNow: function(){ return window.__bolog_backup_now(); },
    showReminderPopup: function(p){ return window.__bolog_reminder_popup(p); },
    hideReminderPopup: function(){ return window.__bolog_hide_reminder_popup(); },
    getAuthState: function(){ return window.__bolog_auth_state(); },
    registerCode: function(p){ return window.__bolog_auth_register_code(p); },
    authRegister: function(p){ return window.__bolog_auth_register(p); },
    authLogin: function(p){ return window.__bolog_auth_login(p); },
    authRelogin: function(p){ return window.__bolog_auth_relogin(p); },
    authLogout: function(p){ return window.__bolog_auth_logout(p); },
    authForgot: function(p){ return window.__bolog_auth_forgot(p); },
    authReset: function(p){ return window.__bolog_auth_reset(p); },
    accountDelete: function(p){ return window.__bolog_account_delete(p); },
    me: function(){ return window.__bolog_me(); },
    changeUsername: function(p){ return window.__bolog_change_username(p); },
    changePassword: function(p){ return window.__bolog_change_password(p); },
    emailCode: function(p){ return window.__bolog_email_code(p); },
    changeEmail: function(p){ return window.__bolog_change_email(p); },
    uploadAvatar: function(p){ return window.__bolog_upload_avatar(p); },
    removeAvatar: function(){ return window.__bolog_remove_avatar(); },
    listDevices: function(){ return window.__bolog_list_devices(); },
    revokeDevice: function(p){ return window.__bolog_revoke_device(p); },
    syncNow: function(){ return window.__bolog_sync_now(); },
    syncResolve: function(p){ return window.__bolog_sync_resolve(p); },
    syncState: function(){ return window.__bolog_sync_state(); },
    checkUpdate: function(){ return window.__bolog_check_update(); },
    updateProgress: function(){ return window.__bolog_update_progress(); },
    installUpdate: function(){ return window.__bolog_install_update(); },
    openExternal: function(p){ return window.__bolog_open_external(p); }
  };
})();`)
	return nil
}

func argMap(v any) map[string]any {
	m, _ := asObject(v)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func argStr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func argBool(m map[string]any, k string) bool {
	b, _ := m[k].(bool)
	return b
}

func prefsPayload(ps *prefsStore) map[string]any {
	p := ps.load()
	return map[string]any{
		"ok": true,
		"prefs": map[string]any{
			"window": map[string]any{"x": p.Window.X, "y": p.Window.Y, "width": p.Window.Width, "height": p.Window.Height},
			"autoBackup": map[string]any{
				"enabled": p.AutoBackup.Enabled, "dir": p.AutoBackup.Dir,
				"keep": p.AutoBackup.Keep, "lastAt": p.AutoBackup.LastAt,
			},
			"trayDisabled": p.TrayDisabled,
			"remind": map[string]any{
				"billDays":      remindBillDays(p),
				"eventDays":     remindEventDays(p),
				"popupDisabled": p.RemindPopupDisabled,
				"itemRemind":    !p.RemindItemDisabled,
				"billRemind":    !p.RemindBillDisabled,
			},
		},
		"autoStart":        autoStartEnabled(),
		"defaultBackupDir": ps.defaultBackupDir(),
	}
}

/** 设置项保存：自动备份 / 托盘常驻 / 开机自启（只接受白名单字段） */
func savePrefsPatch(ps *prefsStore, patch any, testMode bool) map[string]any {
	m, ok := asObject(patch)
	if !ok {
		return map[string]any{"ok": false, "error": "参数格式错误"}
	}
	var wantAuto *autoBackupPref
	var wantTray *bool
	var wantAutoStart *bool
	var wantBillDays *int
	var wantEventDays *int
	var wantPopupDisabled *bool
	var wantItemRemind *bool
	var wantBillRemind *bool
	if rawAB, exists := m["autoBackup"]; exists {
		ab, ok := asObject(rawAB)
		if !ok {
			return map[string]any{"ok": false, "error": "自动备份设置格式错误"}
		}
		cur := ps.load().AutoBackup
		if v, ok := ab["enabled"]; ok {
			b, okb := v.(bool)
			if !okb {
				return map[string]any{"ok": false, "error": "enabled 必须是布尔值"}
			}
			cur.Enabled = b
		}
		if v, ok := ab["dir"]; ok {
			str, oks := v.(string)
			if !oks {
				return map[string]any{"ok": false, "error": "备份文件夹必须是文本"}
			}
			str = strings.TrimSpace(str)
			if str == "" {
				return map[string]any{"ok": false, "error": "备份文件夹不能为空"}
			}
			cur.Dir = str
		}
		if v, ok := ab["keep"]; ok {
			f, okf := isFiniteNumber(v)
			if !okf || f < 1 || f > 50 || math.Trunc(f) != f {
				return map[string]any{"ok": false, "error": "保留份数需为 1–50 的整数"}
			}
			cur.Keep = int(f)
		}
		wantAuto = &cur
	}
	if v, ok := m["trayDisabled"]; ok {
		b, okb := v.(bool)
		if !okb {
			return map[string]any{"ok": false, "error": "trayDisabled 必须是布尔值"}
		}
		wantTray = &b
	}
	if v, ok := m["autoStart"]; ok {
		b, okb := v.(bool)
		if !okb {
			return map[string]any{"ok": false, "error": "autoStart 必须是布尔值"}
		}
		wantAutoStart = &b
	}
	if rawRemind, exists := m["remind"]; exists {
		rm, ok := asObject(rawRemind)
		if !ok {
			return map[string]any{"ok": false, "error": "提醒设置格式错误"}
		}
		if v, ok := rm["billDays"]; ok {
			f, okf := isFiniteNumber(v)
			if !okf || f < 0 || f > maxRemindBeforeDays || math.Trunc(f) != f {
				return map[string]any{"ok": false, "error": "账单提醒默认提前天数需为 0–365 的整数"}
			}
			n := int(f)
			wantBillDays = &n
		}
		if v, ok := rm["eventDays"]; ok {
			f, okf := isFiniteNumber(v)
			if !okf || f < 0 || f > maxRemindBeforeDays || math.Trunc(f) != f {
				return map[string]any{"ok": false, "error": "事件提醒默认提前天数需为 0–365 的整数"}
			}
			n := int(f)
			wantEventDays = &n
		}
		if v, ok := rm["popupDisabled"]; ok {
			b, okb := v.(bool)
			if !okb {
				return map[string]any{"ok": false, "error": "popupDisabled 必须是布尔值"}
			}
			wantPopupDisabled = &b
		}
		if v, ok := rm["itemRemind"]; ok {
			b, okb := v.(bool)
			if !okb {
				return map[string]any{"ok": false, "error": "itemRemind 必须是布尔值"}
			}
			wantItemRemind = &b
		}
		if v, ok := rm["billRemind"]; ok {
			b, okb := v.(bool)
			if !okb {
				return map[string]any{"ok": false, "error": "billRemind 必须是布尔值"}
			}
			wantBillRemind = &b
		}
	}
	if wantAuto != nil || wantTray != nil || wantBillDays != nil || wantEventDays != nil || wantPopupDisabled != nil || wantItemRemind != nil || wantBillRemind != nil {
		_, err := ps.update(func(p *appPrefs) {
			if wantAuto != nil {
				p.AutoBackup = *wantAuto
			}
			if wantTray != nil {
				p.TrayDisabled = *wantTray
			}
			if wantBillDays != nil {
				v := *wantBillDays
				p.RemindBillDays = &v
			}
			if wantEventDays != nil {
				v := *wantEventDays
				p.RemindEventDays = &v
			}
			if wantPopupDisabled != nil {
				p.RemindPopupDisabled = *wantPopupDisabled
			}
			if wantItemRemind != nil {
				p.RemindItemDisabled = !*wantItemRemind
			}
			if wantBillRemind != nil {
				p.RemindBillDisabled = !*wantBillRemind
			}
		})
		if err != nil {
			return map[string]any{"ok": false, "error": "保存设置失败：" + err.Error()}
		}
		if wantTray != nil && !testMode {
			traySetEnabled(!*wantTray)
		}
		if wantPopupDisabled != nil && *wantPopupDisabled {
			popupHide()
		}
	}
	if wantAutoStart != nil {
		if _, err := setAutoStart(*wantAutoStart); err != nil {
			return map[string]any{"ok": false, "error": "设置开机自启失败：" + err.Error()}
		}
	}
	return prefsPayload(ps)
}

func backupFileName(d time.Time) string {
	return fmt.Sprintf("BoLog-备份-%04d%02d%02d-%02d%02d.json", d.Year(), int(d.Month()), d.Day(), d.Hour(), d.Minute())
}
