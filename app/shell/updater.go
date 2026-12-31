package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

/** 由 main() 在窗口创建后设置：请求应用正常退出（含托盘常驻时真正关闭） */
var appQuitFn func()

/** 下载 / 安装进度（前端轮询 __bolog_update_progress 来画进度条） */
type updateProgressState struct {
	mu      sync.Mutex
	active  bool
	phase   string
	done    int64
	total   int64
	message string
	errMsg  string
}

var updateProg updateProgressState

func (p *updateProgressState) reset() {
	p.mu.Lock()
	p.active, p.phase, p.done, p.total, p.message, p.errMsg = true, "checking", 0, 0, "正在检查版本…", ""
	p.mu.Unlock()
}

func (p *updateProgressState) set(phase string, done, total int64, msg string) {
	p.mu.Lock()
	p.active, p.phase, p.done, p.total, p.message = true, phase, done, total, msg
	p.mu.Unlock()
}

func (p *updateProgressState) fail(msg string) {
	p.mu.Lock()
	p.active, p.phase, p.errMsg = false, "error", msg
	if p.message == "" {
		p.message = msg
	}
	p.mu.Unlock()
}

func (p *updateProgressState) payload() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	percent := 0
	switch {
	case p.total > 0:
		percent = int(p.done * 100 / p.total)
	case p.phase == "verifying" || p.phase == "installing" || p.phase == "starting":
		percent = 100
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	return map[string]any{
		"active": p.active, "phase": p.phase, "done": p.done, "total": p.total,
		"percent": percent, "message": p.message, "error": p.errMsg,
	}
}

type updateManifest struct {
	Version     string `json:"version"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	Notes       string `json:"notes"`
	Mandatory   bool   `json:"mandatory"`
	MinVersion  string `json:"minVersion"`
	PublishedAt string `json:"publishedAt"`
}

type updater struct {
	st         *Storage
	updateBase string
	client     *http.Client
	transport  *http.Transport
}

func newUpdater(st *Storage) *updater {
	tr := newHTTPTransport()
	return &updater{st: st, updateBase: defaultUpdateBase(), client: &http.Client{Timeout: 30 * time.Second, Transport: tr}, transport: tr}
}

func parseVer(v string) []int {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V"))
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	out := make([]int, 3)
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out
}

/** 语义化版本比较：a>b 返回 1，a<b 返回 -1，相等 0 */
func compareVersions(a, b string) int {
	pa, pb := parseVer(a), parseVer(b)
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
	}
	return 0
}

func (u *updater) fetchManifest() (*updateManifest, error) {
	endpoint := u.updateBase + "/win/latest.json?_=" + strconv.FormatInt(time.Now().UnixMilli(), 10)
	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("User-Agent", "BoLog/"+appVersion)
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接更新服务器失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("更新服务器返回 %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if err != nil {
		return nil, err
	}
	var m updateManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("更新清单格式不正确")
	}
	if strings.TrimSpace(m.Version) == "" || !isHex64(m.SHA256) {
		return nil, fmt.Errorf("更新清单不完整")
	}
	if m.URL == "" {
		return nil, fmt.Errorf("更新清单缺少下载地址")
	}
	return &m, nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range strings.ToLower(s) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (u *updater) CheckUpdate() map[string]any {
	m, err := u.fetchManifest()
	if err != nil {
		return map[string]any{"ok": false, "code": "UPDATE_CHECK_FAILED", "error": err.Error()}
	}
	has := compareVersions(m.Version, appVersion) > 0
	res := map[string]any{
		"ok": true, "hasUpdate": has, "current": appVersion, "latest": m.Version,
		"notes": m.Notes, "size": m.Size, "mandatory": m.Mandatory, "minVersion": m.MinVersion,
	}
	if has {
		res["url"] = m.URL
	}
	return res
}

func (u *updater) downloadVerified(m *updateManifest) (string, error) {
	parsed, err := url.Parse(m.URL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", fmt.Errorf("下载地址无效")
	}
	updatesDir := filepath.Join(u.st.dataDir, "updates")
	if err := os.MkdirAll(updatesDir, 0755); err != nil {
		return "", err
	}
	finalPath := filepath.Join(updatesDir, "BoLog-Setup-"+m.Version+".exe")
	partPath := finalPath + ".part"
	_ = os.Remove(partPath)
	client := &http.Client{Timeout: 0, Transport: u.transport}
	req, err := http.NewRequest("GET", m.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "BoLog/"+appVersion)
	updateProg.set("downloading", 0, m.Size, "正在下载新版本 v"+m.Version+"…")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载更新失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("下载更新失败（HTTP %d）", resp.StatusCode)
	}
	total := m.Size
	if total <= 0 && resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	updateProg.set("downloading", 0, total, "正在下载新版本 v"+m.Version+"…")
	f, err := os.Create(partPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	const maxSize = 200 << 20
	buf := make([]byte, 64*1024)
	var n int64
	for {
		nr, rerr := resp.Body.Read(buf)
		if nr > 0 {
			if n+int64(nr) > maxSize {
				_ = f.Close()
				_ = os.Remove(partPath)
				return "", fmt.Errorf("更新包超过大小上限")
			}
			if _, werr := f.Write(buf[:nr]); werr != nil {
				_ = f.Close()
				_ = os.Remove(partPath)
				return "", fmt.Errorf("写入更新包失败：%v", werr)
			}
			_, _ = h.Write(buf[:nr])
			n += int64(nr)
			updateProg.set("downloading", n, total, "正在下载新版本 v"+m.Version+"…")
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			_ = os.Remove(partPath)
			return "", fmt.Errorf("下载更新中断：%v", rerr)
		}
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(partPath)
		return "", closeErr
	}
	if m.Size > 0 && n != m.Size {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("更新包大小不符（期望 %d，实际 %d）", m.Size, n)
	}
	updateProg.set("verifying", n, n, "正在校验更新包…")
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, m.SHA256) {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("更新包校验失败（SHA-256 不匹配）")
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		return "", err
	}
	return finalPath, nil
}

/** 去掉所有更新相关环境变量，避免更新助手重启后的应用再次进入助手流程（死循环） */
func cleanUpdateEnv(env []string, extra map[string]string) []string {
	out := make([]string, 0, len(env)+len(extra))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		u := strings.ToUpper(k)
		if u == "BOLOG_APPLY_UPDATE" || strings.HasPrefix(u, "BOLOG_UPDATE_") {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

/** 检查更新 + 下载 + 校验；默认校验通过后启动更新助手并退出，环境变量 BOLOG_UPDATE_DRY=1 时只下载校验不安装（测试用） */
func (u *updater) InstallUpdate(dryRun bool) map[string]any {
	updateProg.reset()
	fail := func(code, msg string) map[string]any {
		updateProg.fail(msg)
		return map[string]any{"ok": false, "code": code, "error": msg}
	}
	updateProg.set("checking", 0, 0, "正在检查版本…")
	m, err := u.fetchManifest()
	if err != nil {
		return fail("UPDATE_CHECK_FAILED", err.Error())
	}
	if compareVersions(m.Version, appVersion) <= 0 {
		updateProg.set("installing", 1, 1, "当前已是最新版本")
		return map[string]any{"ok": false, "code": "UP_TO_DATE", "error": "当前已是最新版本"}
	}
	setupPath, err := u.downloadVerified(m)
	if err != nil {
		return fail("UPDATE_DOWNLOAD_FAILED", err.Error())
	}
	if dryRun {
		updateProg.set("installing", 1, 1, "更新包已下载并校验通过")
		return map[string]any{"ok": true, "dryRun": true, "version": m.Version, "path": setupPath}
	}
	updateProg.set("installing", 1, 1, "更新包校验通过，正在准备安装…")
	exePath, err := os.Executable()
	if err != nil {
		return fail("UPDATE_FAILED", "无法定位当前程序："+err.Error())
	}
	exePath, _ = filepath.Abs(exePath)
	// 复制自身作为更新助手（在临时目录运行，避免占用安装目录的 BoLog.exe）
	selfBytes, err := os.ReadFile(exePath)
	if err != nil {
		return fail("UPDATE_FAILED", "读取程序文件失败："+err.Error())
	}
	helperPath := filepath.Join(os.TempDir(), "BoLog-updater-"+m.Version+".exe")
	if err := os.WriteFile(helperPath, selfBytes, 0755); err != nil {
		return fail("UPDATE_FAILED", "准备更新助手失败："+err.Error())
	}
	cmd := exec.Command(helperPath)
	cmd.Env = append(os.Environ(),
		"BOLOG_APPLY_UPDATE=1",
		"BOLOG_UPDATE_PID="+strconv.Itoa(os.Getpid()),
		"BOLOG_UPDATE_SETUP="+setupPath,
		"BOLOG_UPDATE_EXE="+exePath,
		"BOLOG_UPDATE_VERSION="+m.Version,
		"BOLOG_UPDATE_DATA="+u.st.dataDir,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | 0x00000200} // DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP
	if err := cmd.Start(); err != nil {
		return fail("UPDATE_FAILED", "启动更新助手失败："+err.Error())
	}
	_ = cmd.Process.Release()
	updateProg.set("starting", 1, 1, "下载完成，正在安装新版本 v"+m.Version+"…")
	go func() {
		time.Sleep(800 * time.Millisecond)
		if appQuitFn != nil {
			appQuitFn()
		}
	}()
	return map[string]any{"ok": true, "restarting": true, "version": m.Version}
}

/** 更新助手入口：等主程序退出 → 写更新标记 → 静默跑新安装包 → 启动新版（清理更新环境变量，避免重启后的应用再次进入助手流程） */
func runUpdateHelperIfRequested() bool {
	if os.Getenv("BOLOG_APPLY_UPDATE") != "1" {
		return false
	}
	pid, _ := strconv.Atoi(os.Getenv("BOLOG_UPDATE_PID"))
	setup := os.Getenv("BOLOG_UPDATE_SETUP")
	exe := os.Getenv("BOLOG_UPDATE_EXE")
	version := os.Getenv("BOLOG_UPDATE_VERSION")
	dataDir := os.Getenv("BOLOG_UPDATE_DATA")
	if setup == "" || exe == "" {
		return true
	}
	if pid > 0 {
		waitProcessExit(pid, 120*time.Second)
	}
	if dataDir == "" {
		dataDir = filepath.Join(filepath.Dir(exe), "data")
	}
	flagDir := dataDir
	_ = os.MkdirAll(flagDir, 0755)
	flag := filepath.Join(flagDir, ".updating")
	_ = os.WriteFile(flag, []byte("1"), 0644)
	runErr := func() error {
		defer os.Remove(flag)
		c := exec.Command(setup, "/S")
		c.Env = cleanUpdateEnv(os.Environ(), nil)
		return c.Run()
	}()
	notice := "ok"
	if runErr != nil {
		notice = "fail"
	} else {
		_ = os.Remove(setup) // 安装成功后清掉下载的安装包；失败则保留在 data/updates 里方便手动运行
	}
	// 启动新版（或安装失败时重新启动旧版）前清掉所有更新变量，只带更新结果提示
	env := cleanUpdateEnv(os.Environ(), map[string]string{
		"BOLOG_UPDATE_NOTICE": notice + ":" + version,
	})
	cmd := exec.Command(exe)
	cmd.Env = env
	cmd.Dir = filepath.Dir(exe)
	_ = cmd.Start()
	return true
}

func waitProcessExit(pid int, timeout time.Duration) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	openProc := kernel32.NewProc("OpenProcess")
	waitProc := kernel32.NewProc("WaitForSingleObject")
	closeProc := kernel32.NewProc("CloseHandle")
	const synchronize = 0x00100000
	h, _, _ := openProc.Call(synchronize, 0, uintptr(pid))
	if h == 0 {
		time.Sleep(3 * time.Second)
		return
	}
	defer closeProc.Call(h)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		r, _, _ := waitProc.Call(h, 2000)
		if r == 0 { // WAIT_OBJECT_0
			return
		}
		if r != 0x102 { // WAIT_TIMEOUT 以外的结果也继续等（如 0xFFFFFFFF 失败时避免死等）
			if r == 0xFFFFFFFF {
				time.Sleep(500 * time.Millisecond)
				return
			}
		}
	}
}

/** 用系统默认浏览器 / 邮件客户端打开外部链接（仅允许 http/https） */
func openExternalURL(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return map[string]any{"ok": false, "error": "只支持打开 http/https 链接"}
	}
	if err := exec.Command("rundll32", "url.dll,FileProtocolHandler", raw).Start(); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true}
}
