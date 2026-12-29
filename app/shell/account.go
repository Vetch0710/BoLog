package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

/** 在线版（1.2.0）：账号 / 令牌 / 同步进度。存 data/sync.json，不进备份 */
type accountState struct {
	UserID       string `json:"userId,omitempty"`
	Email        string `json:"email,omitempty"`
	DeviceID     string `json:"deviceId,omitempty"`
	AccessToken  string `json:"accessToken,omitempty"`
	AccessExp    int64  `json:"accessExp,omitempty"` // unix 秒
	RefreshToken string `json:"refreshToken,omitempty"`
	SyncUser     string `json:"syncUser,omitempty"`   // Revision/LastHash 所属账号（退出后保留，同账号重登可续用）
	Revision     int64  `json:"revision,omitempty"`   // 上次同步成功的云端 revision
	LastHash     string `json:"lastHash,omitempty"`   // 上次同步成功的本地文档哈希（用于判断本地是否有改动）
	LastSyncAt   int64  `json:"lastSyncAt,omitempty"` // 毫秒
}

type accountManager struct {
	mu        sync.Mutex
	st        *Storage
	file      string
	apiBase   string
	data      accountState
	client    *http.Client
	transport *http.Transport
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
	am := &accountManager{
		st:        st,
		file:      filepath.Join(st.dataDir, "sync.json"),
		apiBase:   defaultAPIBase(),
		transport: tr,
		client:    &http.Client{Timeout: 25 * time.Second, Transport: tr},
	}
	if b, err := os.ReadFile(am.file); err == nil {
		_ = json.Unmarshal(b, &am.data)
	}
	return am
}

func (a *accountManager) saveLocked() {
	b, _ := json.MarshalIndent(a.data, "", "  ")
	_ = os.MkdirAll(a.st.dataDir, 0755)
	_ = writeFileAtomic(a.file, b, 0600)
}

func (a *accountManager) loggedIn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.RefreshToken != "" && a.data.UserID != ""
}

func (a *accountManager) snapshot() accountState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data
}

func (a *accountManager) statePayload() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	logged := a.data.RefreshToken != "" && a.data.UserID != ""
	return map[string]any{
		"ok":         true,
		"loggedIn":   logged,
		"email":      a.data.Email,
		"userId":     a.data.UserID,
		"revision":   a.data.Revision,
		"lastSyncAt": a.data.LastSyncAt,
	}
}

func (a *accountManager) applySessionLocked(resp map[string]any, resetSync bool) {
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
	if u, ok := asObject(resp["user"]); ok {
		if id, ok := u["id"].(string); ok {
			a.data.UserID = id
		}
		if em, ok := u["email"].(string); ok {
			a.data.Email = em
		}
	}
	if resetSync {
		// 同一账号重新登录：沿用上次同步进度；换账号则清零，避免把上一个账号的本机数据当成已同步
		if a.data.SyncUser != a.data.UserID {
			a.data.Revision = 0
			a.data.LastHash = ""
			a.data.LastSyncAt = 0
		}
		a.data.SyncUser = a.data.UserID
	}
}

/** 退出登录 / 登录失效：清掉令牌与用户信息，保留本机同步进度（同账号再登录可续用） */
func (a *accountManager) clearSession() {
	a.mu.Lock()
	defer a.mu.Unlock()
	syncUser, rev, hash, at := a.data.SyncUser, a.data.Revision, a.data.LastHash, a.data.LastSyncAt
	a.data = accountState{SyncUser: syncUser, Revision: rev, LastHash: hash, LastSyncAt: at}
	a.saveLocked()
}

/** 注销账号：清空全部本地登录信息与同步进度 */
func (a *accountManager) clearAllSession() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.data = accountState{}
	a.saveLocked()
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

/** 不要求登录态：注册 / 验证 / 登录 / 重发 / 忘记密码 / 重置 */
func (a *accountManager) publicPost(path string, payload map[string]any) map[string]any {
	status, resp, err := a.rawJSON("POST", path, "", payload, 20*time.Second)
	if err != nil {
		return netErr(err)
	}
	return normalizeAPIResp(status, resp)
}

func (a *accountManager) Register(email string, agree bool, invite string) map[string]any {
	return a.publicPost("/api/auth/register", map[string]any{"email": email, "agree": agree, "invite": invite})
}

func (a *accountManager) Resend(email string) map[string]any {
	return a.publicPost("/api/auth/resend", map[string]any{"email": email})
}

func (a *accountManager) Forgot(email string) map[string]any {
	return a.publicPost("/api/auth/forgot", map[string]any{"email": email})
}

func (a *accountManager) Reset(email, code, newPassword string) map[string]any {
	return a.publicPost("/api/auth/reset", map[string]any{"email": email, "code": code, "newPassword": newPassword})
}

func (a *accountManager) VerifyCode(email, code string) map[string]any {
	return a.publicPost("/api/auth/verify-code", map[string]any{"email": email, "code": code})
}

func (a *accountManager) CompleteRegister(ticket, password string) map[string]any {
	status, resp, err := a.rawJSON("POST", "/api/auth/register/complete", "", map[string]any{"ticket": ticket, "password": password, "device": "Windows 设备"}, 20*time.Second)
	if err != nil {
		return netErr(err)
	}
	resp = normalizeAPIResp(status, resp)
	if resp["ok"] == true {
		a.mu.Lock()
		a.applySessionLocked(resp, true)
		a.saveLocked()
		a.mu.Unlock()
		return map[string]any{"ok": true, "user": resp["user"]}
	}
	return resp
}

func (a *accountManager) Login(email, password string) map[string]any {
	status, resp, err := a.rawJSON("POST", "/api/auth/login", "", map[string]any{"email": email, "password": password, "device": "Windows 设备"}, 20*time.Second)
	if err != nil {
		return netErr(err)
	}
	resp = normalizeAPIResp(status, resp)
	if resp["ok"] == true {
		a.mu.Lock()
		a.applySessionLocked(resp, true)
		a.saveLocked()
		a.mu.Unlock()
		return map[string]any{"ok": true, "user": resp["user"]}
	}
	return resp
}

func (a *accountManager) Logout() map[string]any {
	snap := a.snapshot()
	if snap.RefreshToken != "" {
		status, resp, err := a.rawJSON("POST", "/api/auth/logout", "", map[string]any{"refreshToken": snap.RefreshToken}, 12*time.Second)
		_, _ = status, resp
		_ = err
	}
	a.clearSession()
	return map[string]any{"ok": true}
}

// ---------- 令牌刷新 ----------

/** 取可用 access token；过期则用 refresh 换新并落盘。返回 code 非空表示失败 */
func (a *accountManager) accessToken(force bool) (string, string) {
	a.mu.Lock()
	if !force && a.data.AccessToken != "" && a.data.RefreshToken != "" && time.Now().Unix()+60 < a.data.AccessExp {
		tok := a.data.AccessToken
		a.mu.Unlock()
		return tok, ""
	}
	refresh := a.data.RefreshToken
	a.mu.Unlock()
	if refresh == "" {
		return "", "NO_AUTH"
	}
	status, resp, err := a.rawJSON("POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh}, 15*time.Second)
	if err != nil {
		return "", "OFFLINE"
	}
	if status == 200 && resp != nil && resp["ok"] == true {
		a.mu.Lock()
		// 若期间用户已退出 / 换号，丢弃这次刷新结果
		if a.data.RefreshToken == refresh {
			a.applySessionLocked(resp, false)
			a.saveLocked()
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
			a.data.DeviceID = ""
			a.saveLocked()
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

func (a *accountManager) DeleteAccount(password string) map[string]any {
	status, resp, code := a.authedJSON("POST", "/api/account/delete", map[string]any{"password": password}, 20*time.Second)
	if code == "OFFLINE" {
		return map[string]any{"ok": false, "code": "OFFLINE", "error": "网络连接失败，请稍后再试"}
	}
	if code != "" {
		return map[string]any{"ok": false, "code": code, "error": "登录已失效，请重新登录"}
	}
	resp = normalizeAPIResp(status, resp)
	if resp["ok"] == true {
		a.clearAllSession()
	}
	return resp
}

// ---------- 同步进度更新 ----------

func (a *accountManager) updateSyncProgress(rev int64, hash string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.data.Revision = rev
	a.data.LastHash = hash
	a.data.LastSyncAt = time.Now().UnixMilli()
	a.saveLocked()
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

var errSyncPending = errors.New("sync pending")

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
