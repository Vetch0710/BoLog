package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

/**
 * v2.0 账号管理器：
 * - 会话（当前登录账号 + 令牌）存 <数据根>/session.json
 * - 单账号同步进度（Revision / LastHash / LastSyncAt）存 <数据根>/profiles/<userId>/sync.json
 * - 数据文件本身也在 <数据根>/profiles/<userId>/ 下，由 sessionManager 切换 Storage 目录
 */
type accountState struct {
	UserID       string `json:"userId,omitempty"`
	Username     string `json:"username,omitempty"`
	Email        string `json:"email,omitempty"`
	Plan         string `json:"plan,omitempty"`
	AvatarUrl    string `json:"avatarUrl,omitempty"` // 服务端相对路径 /avatars/<uid>?v=<n>
	DeviceID     string `json:"deviceId,omitempty"`
	AccessToken  string `json:"accessToken,omitempty"`
	AccessExp    int64  `json:"accessExp,omitempty"` // unix 秒
	RefreshToken string `json:"refreshToken,omitempty"`
	LastLoginAt  int64  `json:"lastLoginAt,omitempty"`
}

type syncMeta struct {
	Revision   int64  `json:"revision,omitempty"`
	LastHash   string `json:"lastHash,omitempty"`
	LastSyncAt int64  `json:"lastSyncAt,omitempty"`
}

type accountManager struct {
	mu          sync.Mutex
	rootDir     string
	sessionFile string
	apiBase     string
	data        accountState
	profileDir  string
	meta        syncMeta
	needLogin   bool // 令牌失效（refresh 被拒），提示重新登录；本地数据仍可离线使用
	client      *http.Client
	transport   *http.Transport
}

// 所有联网请求共用的连接器：连接超时 5 秒、TLS 握手 6 秒，服务器不可达时尽快失败
func newHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   6 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
}

func defaultAPIBase() string {
	if v := strings.TrimSpace(os.Getenv("BOLOG_API_BASE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://api.bobobo.cyou"
}

func defaultUpdateBase() string {
	if v := strings.TrimSpace(os.Getenv("BOLOG_UPDATE_BASE")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://dl.bobobo.cyou"
}

func newAccountManager(st *Storage) *accountManager {
	tr := newHTTPTransport()
	root := st.dataDir
	am := &accountManager{
		rootDir:     root,
		sessionFile: filepath.Join(root, "session.json"),
		apiBase:     defaultAPIBase(),
		transport:   tr,
		client:      &http.Client{Timeout: 25 * time.Second, Transport: tr},
	}
	if b, err := os.ReadFile(am.sessionFile); err == nil {
		var s accountState
		if json.Unmarshal(b, &s) == nil && s.UserID != "" {
			am.data = s
			if s.RefreshToken == "" {
				am.needLogin = true
			}
		}
	}
	return am
}

func (a *accountManager) saveSessionLocked() {
	if a.data.UserID == "" {
		_ = os.Remove(a.sessionFile)
		return
	}
	b, _ := json.MarshalIndent(a.data, "", "  ")
	_ = os.MkdirAll(a.rootDir, 0755)
	_ = writeFileAtomic(a.sessionFile, b, 0600)
}

/** 当前是否有激活的账号（数据空间属于某个账号）；令牌可能过期仍需重新登录 */
func (a *accountManager) active() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.UserID != ""
}

func (a *accountManager) userID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.UserID
}

/** 是否持有可用会话（有 refresh 且未被标记需要重新登录） */
func (a *accountManager) validSession() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.UserID != "" && a.data.RefreshToken != "" && !a.needLogin
}

func (a *accountManager) applySessionLocked(resp map[string]any) {
	u, _ := asObject(resp["user"])
	if s, ok := resp["access"].(string); ok {
		a.data.AccessToken = s
	}
	if s, ok := resp["refresh"].(string); ok {
		a.data.RefreshToken = s
	}
	if n, ok := isFiniteNumber(resp["expiresIn"]); ok {
		a.data.AccessExp = time.Now().Unix() + int64(n)
	} else {
		a.data.AccessExp = time.Now().Unix() + 7200
	}
	if s, ok := resp["deviceId"].(string); ok {
		a.data.DeviceID = s
	}
	if u != nil {
		if s, ok := u["id"].(string); ok {
			a.data.UserID = s
		}
		a.applyUserLocked(u)
	}
	a.needLogin = false
	a.data.LastLoginAt = time.Now().UnixMilli()
}

func (a *accountManager) applyUserLocked(u map[string]any) {
	if s, ok := u["username"].(string); ok {
		a.data.Username = s
	}
	if s, ok := u["email"].(string); ok {
		a.data.Email = s
	}
	if s, ok := u["plan"].(string); ok {
		a.data.Plan = s
	}
	if s, ok := u["avatarUrl"].(string); ok {
		a.data.AvatarUrl = s
	}
}

/** 用接口返回的 user 更新本地缓存的资料（用户名/邮箱/头像/等级） */
func (a *accountManager) applyUser(u map[string]any) {
	if u == nil {
		return
	}
	a.mu.Lock()
	a.applyUserLocked(u)
	a.saveSessionLocked()
	a.mu.Unlock()
}

func (a *accountManager) fullAvatarURLLocked() string {
	if a.data.AvatarUrl == "" {
		return ""
	}
	if strings.HasPrefix(a.data.AvatarUrl, "http://") || strings.HasPrefix(a.data.AvatarUrl, "https://") {
		return a.data.AvatarUrl
	}
	return strings.TrimRight(a.apiBase, "/") + a.data.AvatarUrl
}

/** 会话切换时直接写入新的账号状态（sessionManager 用） */
func (a *accountManager) adoptSession(resp map[string]any, profileDir string) {
	a.mu.Lock()
	a.data = accountState{}
	a.profileDir = ""
	a.meta = syncMeta{}
	a.applySessionLocked(resp)
	a.profileDir = profileDir
	if profileDir != "" {
		_ = os.MkdirAll(profileDir, 0755)
		// 同一账号再次登录：加载上次的同步进度（revision / lastHash），继续续传而不是当成首次同步
		if b, err := os.ReadFile(filepath.Join(profileDir, "sync.json")); err == nil {
			var m syncMeta
			if json.Unmarshal(b, &m) == nil {
				a.meta = m
			}
		}
	}
	a.saveSessionLocked()
	a.mu.Unlock()
}

/** 清空会话（退出登录 / 注销）：保留 profileDir 下的数据与同步进度 */
func (a *accountManager) dropSession() {
	a.mu.Lock()
	a.data = accountState{}
	a.needLogin = false
	a.profileDir = ""
	a.meta = syncMeta{}
	_ = os.Remove(a.sessionFile)
	a.mu.Unlock()
}

// ---------- 同步进度（按账号目录隔离） ----------

func (a *accountManager) metaFile() string {
	if a.profileDir == "" {
		return ""
	}
	return filepath.Join(a.profileDir, "sync.json")
}

/** 切换到某个账号目录（传空字符串表示回到未登录本地空间）：同时加载该账号的同步进度 */
func (a *accountManager) setProfileDir(dir string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.profileDir = dir
	a.meta = syncMeta{}
	if dir == "" {
		return
	}
	if b, err := os.ReadFile(filepath.Join(dir, "sync.json")); err == nil {
		var m syncMeta
		if json.Unmarshal(b, &m) == nil {
			a.meta = m
		}
	}
}

func (a *accountManager) hasMeta() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.meta.Revision > 0 || a.meta.LastHash != ""
}

func (a *accountManager) snapshotMeta() syncMeta {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.meta
}

func (a *accountManager) updateSyncProgress(rev int64, hash string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.meta.Revision = rev
	a.meta.LastHash = hash
	a.meta.LastSyncAt = time.Now().UnixMilli()
	if f := a.metaFile(); f != "" {
		b, _ := json.MarshalIndent(a.meta, "", "  ")
		_ = os.MkdirAll(a.profileDir, 0755)
		_ = writeFileAtomic(f, b, 0600)
	}
}

/** 重置当前账号同步进度（首登衔接时设置基线用） */
func (a *accountManager) resetMeta() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.meta = syncMeta{}
	if f := a.metaFile(); f != "" {
		_ = os.Remove(f)
	}
}

func (a *accountManager) isNeedLogin() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.needLogin
}

func (a *accountManager) setNeedLogin(v bool) {
	a.mu.Lock()
	a.needLogin = v
	a.mu.Unlock()
}

func (a *accountManager) statePayload() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.data.UserID == "" {
		return map[string]any{
			"ok":           true,
			"loggedIn":     false,
			"sessionValid": false,
			"needLogin":    false,
			"cloudEnabled": cloudEnabled,
		}
	}
	return map[string]any{
		"ok":           true,
		"loggedIn":     true,
		"sessionValid": a.data.RefreshToken != "" && !a.needLogin,
		"needLogin":    a.needLogin,
		"cloudEnabled": cloudEnabled,
		"revision":     a.meta.Revision,
		"lastSyncAt":   a.meta.LastSyncAt,
		"deviceId":     a.data.DeviceID,
		"user": map[string]any{
			"id":        a.data.UserID,
			"username":  a.data.Username,
			"email":     a.data.Email,
			"plan":      a.data.Plan,
			"avatarUrl": a.fullAvatarURLLocked(),
		},
	}
}

// ---------- 基础 HTTP ----------

func (a *accountManager) rawJSON(method, path, token string, body any, timeout time.Duration) (int, map[string]any, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.apiBase+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "BoLog/"+appVersion)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := a.client
	if timeout > 0 {
		client = &http.Client{Timeout: timeout, Transport: a.transport}
	}
	ts0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		debugLog("%s http %s %s err after %v: %v", ts0.Format("15:04:05.000"), method, path, time.Since(ts0).Round(time.Millisecond), err)
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 26<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	debugLog("%s http %s %s status=%d len=%d in %v", ts0.Format("15:04:05.000"), method, path, resp.StatusCode, len(raw), time.Since(ts0).Round(time.Millisecond))
	var m map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			m = nil
		}
	}
	return resp.StatusCode, m, nil
}

func netErr(err error) map[string]any {
	msg := "网络连接失败，请检查网络后重试"
	if err != nil && err.Error() != "" {
		msg = "网络连接失败：" + err.Error()
	}
	return map[string]any{"ok": false, "code": "NETWORK", "error": msg}
}

func normalizeAPIResp(status int, resp map[string]any) map[string]any {
	if resp == nil {
		return map[string]any{"ok": false, "code": "SERVER_ERROR", "error": "服务器返回异常（HTTP " + itoa(status) + "）"}
	}
	if _, hasOk := resp["ok"]; !hasOk {
		resp["ok"] = status >= 200 && status < 300
	}
	if !(status >= 200 && status < 300) {
		if resp["ok"] == true {
			resp["ok"] = false
		}
		if _, hasErr := resp["error"]; !hasErr {
			resp["error"] = "请求失败（HTTP " + itoa(status) + "）"
		}
	}
	return resp
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func deviceName() string {
	h := "Windows 设备"
	if name, err := os.Hostname(); err == nil && strings.TrimSpace(name) != "" {
		h = strings.TrimSpace(name)
	}
	return trimRunes(h, 40)
}

/** 不要求登录态：注册 / 登录 / 找回密码 / 重置密码 */
func (a *accountManager) publicPost(path string, payload map[string]any) map[string]any {
	status, resp, err := a.rawJSON("POST", path, "", payload, 20*time.Second)
	if err != nil {
		return netErr(err)
	}
	return normalizeAPIResp(status, resp)
}

func (a *accountManager) RegisterCode(username, password, email string) map[string]any {
	return a.publicPost("/api/auth/register/code", map[string]any{"username": username, "password": password, "email": email})
}

/** 注册并激活账号。不在此处落盘会话——由 sessionManager 决定数据归属后统一写入 */
func (a *accountManager) Register(username, password, email, code string, agree bool) map[string]any {
	return a.publicPost("/api/auth/register", map[string]any{"username": username, "password": password, "email": email, "code": code, "agree": agree, "device": deviceName()})
}

/** 登录（identifier = 用户名 或 已验证邮箱）。不在此处落盘会话，由 sessionManager 处理 */
func (a *accountManager) LoginRaw(identifier, password string) map[string]any {
	return a.publicPost("/api/auth/login", map[string]any{"identifier": identifier, "password": password, "device": deviceName()})
}

func (a *accountManager) Forgot(email string) map[string]any {
	return a.publicPost("/api/auth/forgot", map[string]any{"email": email})
}

func (a *accountManager) Reset(email, code, newPassword string) map[string]any {
	return a.publicPost("/api/auth/reset", map[string]any{"email": email, "code": code, "newPassword": newPassword})
}

// ---------- 令牌刷新 ----------

/** 取可用 access token；过期则用 refresh 换新并落盘。返回 code 非空表示失败 */
func (a *accountManager) accessToken(force bool) (string, string) {
	a.mu.Lock()
	if !a.needLogin && a.data.UserID != "" && !force && a.data.AccessToken != "" && a.data.RefreshToken != "" && time.Now().Unix()+60 < a.data.AccessExp {
		tok := a.data.AccessToken
		a.mu.Unlock()
		return tok, ""
	}
	if a.needLogin || a.data.UserID == "" {
		a.mu.Unlock()
		return "", "NO_AUTH"
	}
	refresh := a.data.RefreshToken
	a.mu.Unlock()
	if refresh == "" {
		a.setNeedLogin(true)
		return "", "RELOGIN"
	}
	status, resp, err := a.rawJSON("POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh}, 15*time.Second)
	if err != nil {
		return "", "OFFLINE"
	}
	if status == 200 && resp != nil && resp["ok"] == true {
		a.mu.Lock()
		// 若期间用户已退出 / 换号，丢弃这次刷新结果
		if a.data.RefreshToken == refresh {
			a.applySessionLocked(resp)
			a.saveSessionLocked()
			tok := a.data.AccessToken
			a.mu.Unlock()
			return tok, ""
		}
		a.mu.Unlock()
		return "", "NO_AUTH"
	}
	if status == 401 || status == 400 || status == 403 {
		a.mu.Lock()
		if a.data.RefreshToken == refresh {
			a.data.AccessToken = ""
			a.data.AccessExp = 0
			a.data.RefreshToken = ""
			a.needLogin = true
			a.saveSessionLocked()
		}
		a.mu.Unlock()
		return "", "RELOGIN"
	}
	return "", "OFFLINE"
}

/** 带登录态的请求；401 时强制刷新一次后重试 */
func (a *accountManager) authedJSON(method, path string, body any, timeout time.Duration) (int, map[string]any, string) {
	tok, code := a.accessToken(false)
	if code != "" {
		return 0, nil, code
	}
	status, resp, err := a.rawJSON(method, path, tok, body, timeout)
	if err != nil {
		return 0, nil, "OFFLINE"
	}
	if status == 401 {
		tok, code = a.accessToken(true)
		if code != "" {
			return 401, nil, code
		}
		status, resp, err = a.rawJSON(method, path, tok, body, timeout)
		if err != nil {
			return 0, nil, "OFFLINE"
		}
	}
	return status, resp, ""
}

/** 统一封装带登录态的请求结果：网络错误 / 需要重登给出统一 code */
func (a *accountManager) authedResult(method, path string, body any, timeout time.Duration) map[string]any {
	status, resp, code := a.authedJSON(method, path, body, timeout)
	if code == "OFFLINE" {
		return map[string]any{"ok": false, "code": "NETWORK", "error": "网络连接失败，请检查网络后重试"}
	}
	if code == "RELOGIN" || code == "NO_AUTH" {
		return map[string]any{"ok": false, "code": "RELOGIN", "error": "登录已过期，请重新登录"}
	}
	if code != "" {
		return mapError(code)
	}
	out := normalizeAPIResp(status, resp)
	if out["ok"] == true {
		if u, ok := asObject(out["user"]); ok {
			a.applyUser(u)
		}
	}
	return out
}

// ---------- 账号资料接口 ----------

func (a *accountManager) Me() map[string]any {
	return a.authedResult("GET", "/api/me", nil, 15*time.Second)
}

func (a *accountManager) ChangeUsername(username, password string) map[string]any {
	return a.authedResult("PUT", "/api/me/username", map[string]any{"username": username, "password": password}, 20*time.Second)
}

func (a *accountManager) ChangePassword(oldPassword, newPassword string) map[string]any {
	return a.authedResult("PUT", "/api/me/password", map[string]any{"oldPassword": oldPassword, "newPassword": newPassword}, 20*time.Second)
}

func (a *accountManager) EmailCode(email string) map[string]any {
	return a.authedResult("POST", "/api/me/email/code", map[string]any{"email": email}, 20*time.Second)
}

func (a *accountManager) ChangeEmail(email, code string) map[string]any {
	return a.authedResult("PUT", "/api/me/email", map[string]any{"email": email, "code": code}, 20*time.Second)
}

func (a *accountManager) UploadAvatar(dataURL string) map[string]any {
	return a.authedResult("POST", "/api/me/avatar", map[string]any{"data": dataURL}, 30*time.Second)
}

func (a *accountManager) RemoveAvatar() map[string]any {
	return a.authedResult("DELETE", "/api/me/avatar", nil, 20*time.Second)
}

func (a *accountManager) ListDevices() map[string]any {
	return a.authedResult("GET", "/api/me/devices", nil, 15*time.Second)
}

func (a *accountManager) RevokeDevice(id string) map[string]any {
	return a.authedResult("DELETE", "/api/me/devices/"+strings.TrimSpace(id), nil, 15*time.Second)
}

/** 退出登录时吊销服务端会话（短超时、忽略失败） */
func (a *accountManager) revokeCurrentSession() {
	a.mu.Lock()
	refresh := a.data.RefreshToken
	a.mu.Unlock()
	if refresh == "" {
		return
	}
	_, _, _ = a.rawJSON("POST", "/api/auth/logout", "", map[string]any{"refreshToken": refresh}, 5*time.Second)
}

func (a *accountManager) DeleteAccountRemote(password string) map[string]any {
	return a.authedResult("POST", "/api/account/delete", map[string]any{"password": password}, 20*time.Second)
}

func mapError(code string) map[string]any {
	switch code {
	case "NO_AUTH":
		return map[string]any{"ok": false, "code": "NO_AUTH", "error": "请先登录"}
	case "RELOGIN":
		return map[string]any{"ok": false, "code": "RELOGIN", "error": "登录已过期，请重新登录"}
	case "OFFLINE":
		return map[string]any{"ok": false, "code": "OFFLINE", "error": "网络不可用，稍后会自动重试"}
	default:
		return map[string]any{"ok": false, "code": code, "error": "请求失败：" + code}
	}
}

func errFromResp(resp map[string]any) map[string]any {
	if resp == nil {
		return map[string]any{"ok": false, "code": "SERVER_ERROR", "error": "服务器返回异常"}
	}
	code, _ := resp["code"].(string)
	msg, _ := resp["error"].(string)
	if msg == "" {
		msg = "请求失败"
	}
	if code == "" {
		code = "REQUEST_FAILED"
	}
	return map[string]any{"ok": false, "code": code, "error": msg}
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
