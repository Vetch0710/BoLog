package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*httptest.Server, *App) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := Config{JWTSecret: "test-secret", Dev: true, MaxBody: 20 << 20, Version: serverVersion, DBPath: dbPath, AvatarDir: filepath.Join(dir, "avatars")}
	app := newApp(db, cfg)
	srv := httptest.NewServer(app.routes())
	t.Cleanup(srv.Close)
	return srv, app
}

func doReq(t *testing.T, srv *httptest.Server, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		m = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, m
}

const testPw = "Password123"

func registerUser(t *testing.T, srv *httptest.Server, username, email string) map[string]any {
	t.Helper()
	st, r := doReq(t, srv, "POST", "/api/auth/register/code", "", map[string]any{"username": username, "password": testPw, "email": email})
	if st != 200 || r["ok"] != true {
		t.Fatalf("register code %s: %d %v", email, st, r)
	}
	code, _ := r["devCode"].(string)
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": username, "password": testPw, "email": email, "code": code, "agree": true, "device": "测试设备"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("register %s: %d %v", email, st, r)
	}
	return r
}

func TestRegisterAndLogin(t *testing.T) {
	srv, _ := newTestServer(t)

	// 发送验证码只校验邮箱，不需要先填用户名和密码（填写顺序自由）
	st, r := doReq(t, srv, "POST", "/api/auth/register/code", "", map[string]any{"email": "not-an-email"})
	if st != 400 || r["code"] != "INVALID_EMAIL" {
		t.Fatalf("bad email: %d %v", st, r)
	}

	// 正常发码（只需邮箱；大小写、空格归一）
	st, r = doReq(t, srv, "POST", "/api/auth/register/code", "", map[string]any{"email": "  Alice@Example.com "})
	if st != 200 || r["ok"] != true {
		t.Fatalf("send code: %d %v", st, r)
	}
	code, _ := r["devCode"].(string)
	if len(code) != 6 {
		t.Fatalf("expected 6-digit devCode, got %v", r["devCode"])
	}
	// 60 秒冷却
	st, r = doReq(t, srv, "POST", "/api/auth/register/code", "", map[string]any{"email": "alice@example.com"})
	if st != 429 || r["code"] != "CODE_COOLDOWN" {
		t.Fatalf("expected cooldown: %d %v", st, r)
	}

	// 提交注册时统一校验用户名 / 密码 / 协议 / 验证码
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "ab", "password": testPw, "email": "alice@example.com", "code": code, "agree": true})
	if st != 400 || r["code"] != "USERNAME_INVALID" {
		t.Fatalf("short username: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "12345678", "password": testPw, "email": "alice@example.com", "code": code, "agree": true})
	if st != 400 || r["code"] != "USERNAME_INVALID" {
		t.Fatalf("all-digit username: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "alice", "password": "short1", "email": "alice@example.com", "code": code, "agree": true})
	if st != 400 || r["code"] != "WEAK_PASSWORD" {
		t.Fatalf("weak password: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "alice", "password": "abcdefgh", "email": "alice@example.com", "code": code, "agree": true})
	if st != 400 || r["code"] != "WEAK_PASSWORD" {
		t.Fatalf("password without digit: %d %v", st, r)
	}
	// 未同意协议
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "Alice_01", "password": testPw, "email": "alice@example.com", "code": code, "agree": false})
	if st != 400 || r["code"] != "AGREE_REQUIRED" {
		t.Fatalf("agree required: %d %v", st, r)
	}
	// 验证码错误
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "Alice_01", "password": testPw, "email": "alice@example.com", "code": "000000", "agree": true})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("wrong code: %d %v", st, r)
	}
	// 正确验证码 → 注册并自动登录
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "Alice_01", "password": testPw, "email": "alice@example.com", "code": code, "agree": true, "device": "我的电脑"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("register: %d %v", st, r)
	}
	if r["access"] == "" || r["refresh"] == "" {
		t.Fatalf("missing tokens: %v", r)
	}
	user, _ := r["user"].(map[string]any)
	if user["username"] != "Alice_01" || user["email"] != "alice@example.com" || user["plan"] != "free" {
		t.Fatalf("unexpected user: %v", user)
	}
	if user["avatarUrl"] != "" {
		t.Fatalf("new user should have no avatar: %v", user["avatarUrl"])
	}

	// 邮箱已注册：发送验证码时即提前提示（大小写不敏感）
	st, r = doReq(t, srv, "POST", "/api/auth/register/code", "", map[string]any{"email": "ALICE@example.com"})
	if st != 409 || r["code"] != "EMAIL_TAKEN" {
		t.Fatalf("email taken: %d %v", st, r)
	}
	// 用户名占用：提交注册时校验（大小写不敏感）
	st, r = doReq(t, srv, "POST", "/api/auth/register/code", "", map[string]any{"email": "c@example.com"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("send code for bob: %d %v", st, r)
	}
	code2, _ := r["devCode"].(string)
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"username": "ALICE_01", "password": testPw, "email": "c@example.com", "code": code2, "agree": true})
	if st != 409 || r["code"] != "USERNAME_TAKEN" {
		t.Fatalf("username taken: %d %v", st, r)
	}

	// 用户名 + 密码登录（大小写不敏感）
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "alice_01", "password": testPw, "device": "第二台"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("login by username: %d %v", st, r)
	}
	// 邮箱 + 密码登录（大小写与空格归一）
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": " ALICE@example.COM ", "password": testPw, "device": "第三台"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("login by email: %d %v", st, r)
	}
	// 密码错误 / 账号不存在：同一提示
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "alice_01", "password": "WrongPass999"})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" {
		t.Fatalf("wrong password: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "nobody", "password": testPw})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" || r["error"] != "账号或密码不正确" {
		t.Fatalf("unknown user: %d %v", st, r)
	}
	// 未授权访问
	st, _ = doReq(t, srv, "GET", "/api/sync", "", nil)
	if st != 401 {
		t.Fatalf("no auth sync should 401: %d", st)
	}
	// 刷新令牌（轮换）
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "alice_01", "password": testPw})
	refresh, _ := r["refresh"].(string)
	st, r = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh})
	if st != 200 || r["ok"] != true || r["access"] == "" || r["refresh"] == refresh {
		t.Fatalf("refresh: %d %v", st, r)
	}
	if u, _ := r["user"].(map[string]any); u["username"] != "Alice_01" {
		t.Fatalf("refresh should include user profile: %v", r["user"])
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh})
	if st != 401 {
		t.Fatalf("old refresh should be invalid after rotation: %d", st)
	}
	// 退出登录吊销刷新令牌
	refresh2, _ := r["refresh"].(string)
	st, _ = doReq(t, srv, "POST", "/api/auth/logout", "", map[string]any{"refreshToken": refresh2})
	if st != 200 {
		t.Fatalf("logout: %d", st)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh2})
	if st != 401 || r["code"] != "REFRESH_INVALID" {
		t.Fatalf("refresh after logout: %d %v", st, r)
	}
}

func TestProfileLifecycle(t *testing.T) {
	srv, _ := newTestServer(t)
	sessA := registerUser(t, srv, "carol", "carol@example.com")
	tok := sessA["access"].(string)
	registerUser(t, srv, "dave", "dave@example.com")

	// 当前资料
	st, r := doReq(t, srv, "GET", "/api/me", tok, nil)
	if st != 200 || r["ok"] != true {
		t.Fatalf("me: %d %v", st, r)
	}
	if u, _ := r["user"].(map[string]any); u["username"] != "carol" || u["email"] != "carol@example.com" {
		t.Fatalf("me user: %v", r["user"])
	}

	// 修改用户名：密码错 / 被占用 / 成功
	st, r = doReq(t, srv, "PUT", "/api/me/username", tok, map[string]any{"username": "carol2", "password": "WrongPass9"})
	if st != 403 {
		t.Fatalf("change username wrong pw: %d %v", st, r)
	}
	st, r = doReq(t, srv, "PUT", "/api/me/username", tok, map[string]any{"username": "Dave", "password": testPw})
	if st != 409 || r["code"] != "USERNAME_TAKEN" {
		t.Fatalf("change username taken: %d %v", st, r)
	}
	st, r = doReq(t, srv, "PUT", "/api/me/username", tok, map[string]any{"username": "carol2", "password": testPw})
	if st != 200 || r["ok"] != true {
		t.Fatalf("change username: %d %v", st, r)
	}
	if u, _ := r["user"].(map[string]any); u["username"] != "carol2" {
		t.Fatalf("username not updated: %v", r["user"])
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol", "password": testPw})
	if st != 401 {
		t.Fatalf("old username should not login: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol2", "password": testPw})
	if st != 200 {
		t.Fatalf("new username should login: %d", st)
	}

	// 修改密码：另一台设备的令牌在改密后失效，当前设备保持有效
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol2", "password": testPw, "device": "设备2"})
	otherRefresh := r["refresh"].(string)
	st, r = doReq(t, srv, "PUT", "/api/me/password", tok, map[string]any{"oldPassword": "WrongPass9", "newPassword": "NewPass12345"})
	if st != 403 {
		t.Fatalf("change pw wrong old: %d %v", st, r)
	}
	st, r = doReq(t, srv, "PUT", "/api/me/password", tok, map[string]any{"oldPassword": testPw, "newPassword": testPw})
	if st != 400 || r["code"] != "SAME_PASSWORD" {
		t.Fatalf("same pw: %d %v", st, r)
	}
	st, r = doReq(t, srv, "PUT", "/api/me/password", tok, map[string]any{"oldPassword": testPw, "newPassword": "NewPass12345"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("change pw: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": otherRefresh})
	if st != 401 {
		t.Fatalf("other device should be revoked after password change: %d %v", st, r)
	}
	st, r = doReq(t, srv, "GET", "/api/me", tok, nil)
	if st != 200 {
		t.Fatalf("current device should stay logged in: %d %v", st, r)
	}
	newPw := "NewPass12345"
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol2", "password": testPw})
	if st != 401 {
		t.Fatalf("old password should fail: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol2", "password": newPw})
	if st != 200 {
		t.Fatalf("new password should login: %d", st)
	}

	// 更换邮箱
	st, r = doReq(t, srv, "POST", "/api/me/email/code", tok, map[string]any{"email": "carol@example.com"})
	if st != 400 || r["code"] != "SAME_EMAIL" {
		t.Fatalf("same email: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/me/email/code", tok, map[string]any{"email": "dave@example.com"})
	if st != 409 || r["code"] != "EMAIL_TAKEN" {
		t.Fatalf("email taken: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/me/email/code", tok, map[string]any{"email": "carol.new@example.com"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("email code: %d %v", st, r)
	}
	emCode, _ := r["devCode"].(string)
	st, r = doReq(t, srv, "POST", "/api/me/email/code", tok, map[string]any{"email": "carol.new@example.com"})
	if st != 429 || r["code"] != "CODE_COOLDOWN" {
		t.Fatalf("email code cooldown: %d %v", st, r)
	}
	st, r = doReq(t, srv, "PUT", "/api/me/email", tok, map[string]any{"email": "carol.new@example.com", "code": "000000"})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("email wrong code: %d %v", st, r)
	}
	st, r = doReq(t, srv, "PUT", "/api/me/email", tok, map[string]any{"email": "carol.new@example.com", "code": emCode})
	if st != 200 || r["ok"] != true {
		t.Fatalf("email change: %d %v", st, r)
	}
	if u, _ := r["user"].(map[string]any); u["email"] != "carol.new@example.com" {
		t.Fatalf("email not updated: %v", r["user"])
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol@example.com", "password": newPw})
	if st != 401 {
		t.Fatalf("old email should not login: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol.new@example.com", "password": newPw})
	if st != 200 {
		t.Fatalf("new email should login: %d", st)
	}

	// 头像上传 / 读取 / 删除
	dataURL := makeAvatarDataURL(t, 64, 64)
	st, r = doReq(t, srv, "POST", "/api/me/avatar", tok, map[string]any{"data": dataURL})
	if st != 200 || r["ok"] != true {
		t.Fatalf("avatar upload: %d %v", st, r)
	}
	u, _ := r["user"].(map[string]any)
	av, _ := u["avatarUrl"].(string)
	if !strings.HasPrefix(av, "/avatars/") || !strings.Contains(av, "?v=") {
		t.Fatalf("avatarUrl: %v", av)
	}
	resp, err := http.Get(srv.URL + av)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || len(body) == 0 {
		t.Fatalf("avatar get: %d %s len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
	}
	st, r = doReq(t, srv, "POST", "/api/me/avatar", tok, map[string]any{"data": "data:text/plain;base64,aGVsbG8="})
	if st != 400 || r["code"] != "BAD_IMAGE" {
		t.Fatalf("bad avatar: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/me/avatar", tok, map[string]any{"data": makeAvatarDataURL(t, 1024, 1024)})
	if st != 400 || r["code"] != "BAD_DIMENSIONS" {
		t.Fatalf("avatar dimensions: %d %v", st, r)
	}
	st, r = doReq(t, srv, "DELETE", "/api/me/avatar", tok, nil)
	if st != 200 || r["ok"] != true {
		t.Fatalf("avatar delete: %d %v", st, r)
	}
	if u, _ := r["user"].(map[string]any); u["avatarUrl"] != "" {
		t.Fatalf("avatar should be cleared: %v", r["user"])
	}
	resp, err = http.Get(srv.URL + av)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("avatar file should be removed: %d", resp.StatusCode)
	}

	// 设备管理：新登录一台 → 列表含当前设备标记；下线另一台
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol2", "password": newPw, "device": "备用电脑"})
	dev2 := r["deviceId"].(string)
	dev2Refresh := r["refresh"].(string)
	st, r = doReq(t, srv, "GET", "/api/me/devices", tok, nil)
	if st != 200 {
		t.Fatalf("devices: %d %v", st, r)
	}
	list, _ := r["devices"].([]any)
	if len(list) < 2 {
		t.Fatalf("expected >=2 devices: %v", list)
	}
	currentCount := 0
	for _, raw := range list {
		d := raw.(map[string]any)
		if d["current"] == true {
			currentCount++
		}
	}
	if currentCount != 1 {
		t.Fatalf("expected exactly 1 current device: %v", list)
	}
	st, r = doReq(t, srv, "DELETE", "/api/me/devices/"+dev2, tok, nil)
	if st != 200 {
		t.Fatalf("revoke device: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": dev2Refresh})
	if st != 401 {
		t.Fatalf("revoked device refresh should fail: %d %v", st, r)
	}

	// 注销账号：密码错误拒绝；正确后数据清空、无法登录
	st, r = doReq(t, srv, "POST", "/api/account/delete", tok, map[string]any{"password": "WrongPass9"})
	if st != 403 {
		t.Fatalf("delete account wrong pw: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/account/delete", tok, map[string]any{"password": newPw})
	if st != 200 || r["ok"] != true {
		t.Fatalf("delete account: %d %v", st, r)
	}
	st, _ = doReq(t, srv, "GET", "/api/me", tok, nil)
	if st != 401 {
		t.Fatalf("deleted account token should be invalid: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "carol2", "password": newPw})
	if st != 401 {
		t.Fatalf("deleted account should not login: %d", st)
	}
}

func makeAvatarDataURL(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 0x2E, G: 0x3A, B: 0x5C, A: 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

const (
	forgotUnifiedMsg = "如果该邮箱已注册，重置验证码已发送，请查收邮箱"
	codeUnifiedMsg   = "验证码不正确或已过期，请重新获取"
)

func TestForgotResetAndNoEnumeration(t *testing.T) {
	srv, _ := newTestServer(t)
	registerUser(t, srv, "victim", "victim@example.com")

	// 未注册邮箱找出 → 同样成功文案但不发码
	st, r := doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "nobody@example.com"})
	if st != 200 || r["ok"] != true || r["devCode"] != nil || r["message"] != forgotUnifiedMsg {
		t.Fatalf("forgot unknown: %d %v", st, r)
	}
	// 未注册邮箱走重置接口 → 与验证码错误统一提示
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "nobody@example.com", "code": "123456", "newPassword": "NewPassword456"})
	if st != 400 || r["code"] != "CODE_INVALID" || r["error"] != codeUnifiedMsg {
		t.Fatalf("reset unknown email: %d %v", st, r)
	}
	// 已注册 → 发码
	st, r = doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "victim@example.com"})
	if st != 200 || r["devCode"] == nil || r["message"] != forgotUnifiedMsg {
		t.Fatalf("forgot: %d %v", st, r)
	}
	code := r["devCode"].(string)
	// 冷却
	st, r = doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "victim@example.com"})
	if st != 429 || r["code"] != "CODE_COOLDOWN" {
		t.Fatalf("forgot cooldown: %d %v", st, r)
	}
	// 错误验证码 / 弱密码
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "victim@example.com", "code": "000000", "newPassword": "NewPassword456"})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("reset wrong code: %d %v", st, r)
	}
	// 登录：不存在账号与错误密码响应一致
	st1, r1 := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "ghost@example.com", "password": "Password123"})
	st2, r2 := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "victim@example.com", "password": "WrongPass1"})
	if st1 != 401 || st2 != 401 || r1["code"] != "INVALID_CREDENTIALS" || r2["code"] != "INVALID_CREDENTIALS" || r1["error"] != r2["error"] {
		t.Fatalf("login responses differ: %d %v | %d %v", st1, r1, st2, r2)
	}
	// 重置：弱密码不消耗验证码；成功后可登录，旧密码失效，旧 refresh 全部吊销
	_, login := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "victim", "password": testPw})
	oldRefresh := login["refresh"].(string)
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "victim@example.com", "code": code, "newPassword": "short"})
	if st != 400 || r["code"] != "WEAK_PASSWORD" {
		t.Fatalf("reset weak pw: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "victim@example.com", "code": code, "newPassword": "NewPassword456"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("reset: %d %v", st, r)
	}
	// 同一验证码不能复用
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "victim@example.com", "code": code, "newPassword": "AnotherPass123"})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("reset code reuse: %d %v", st, r)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": oldRefresh})
	if st != 401 {
		t.Fatalf("old refresh should be revoked after reset: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "victim", "password": testPw})
	if st != 401 {
		t.Fatalf("old password should fail after reset: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "victim@example.com", "password": "NewPassword456"})
	if st != 200 {
		t.Fatalf("new password should login after reset: %d", st)
	}

	// 同一账号 15 分钟内连续失败 5 次后锁定（即使密码正确也 429）；其他账号不受影响
	// （本用例前面登录对比时 victim 已失败过 1 次，这里再失败 4 次即达到阈值）
	registerUser(t, srv, "other", "other@example.com")
	for i := 0; i < 4; i++ {
		st, r := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "victim", "password": "WrongPass1"})
		if st != 401 || r["code"] != "INVALID_CREDENTIALS" {
			t.Fatalf("fail attempt %d: %d %v", i+1, st, r)
		}
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "victim", "password": "NewPassword456"})
	if st != 429 || r["code"] != "RATE_LIMIT" {
		t.Fatalf("locked account should 429: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"identifier": "other", "password": testPw})
	if st != 200 || r["ok"] != true {
		t.Fatalf("other account should still login: %d %v", st, r)
	}
}

func mkBody() stateBody {
	return createInitialState(nowMs())
}

func cloneSlice(in []any) []any {
	b, _ := json.Marshal(in)
	var out []any
	_ = json.Unmarshal(b, &out)
	return out
}

func cloneMap(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

/** 与 base 共用同一批分类 ID（真实多端数据来自同一份同步文档） */
func likeState(base stateBody) stateBody {
	b := createInitialState(nowMs())
	b.Categories = cloneSlice(base.Categories)
	return b
}

func addItemT(b *stateBody, over map[string]any) map[string]any {
	ts := float64(nowMs())
	m := map[string]any{"id": uuidV4(), "name": "测试事项", "type": "check", "unit": "", "active": true, "createdAt": ts, "updatedAt": ts}
	for k, v := range over {
		m[k] = v
	}
	b.Items = append(b.Items, m)
	return m
}

func addLogT(b *stateBody, itemID string, over map[string]any) map[string]any {
	ts := float64(nowMs())
	m := map[string]any{"id": uuidV4(), "itemId": itemID, "date": "2026-12-20", "value": 1.0, "note": "", "createdAt": ts, "updatedAt": ts}
	for k, v := range over {
		m[k] = v
	}
	b.Logs = append(b.Logs, m)
	return m
}

func addRecurringT(b *stateBody, over map[string]any) map[string]any {
	ts := float64(nowMs())
	catID := ""
	for _, raw := range b.Categories {
		if c, ok := raw.(map[string]any); ok && c["kind"] == "expense" {
			catID, _ = c["id"].(string)
			break
		}
	}
	m := map[string]any{"id": uuidV4(), "name": "视频会员", "kind": "expense", "amount": 25.0, "categoryId": catID, "cycle": "monthly", "day": 15.0, "nextDate": "2027-01-15", "remindBeforeDays": 1.0, "note": "", "enabled": true, "createdAt": ts, "updatedAt": ts}
	for k, v := range over {
		m[k] = v
	}
	b.Recurring = append(b.Recurring, m)
	return m
}

func addReminderT(b *stateBody, over map[string]any) map[string]any {
	ts := float64(nowMs())
	m := map[string]any{"id": uuidV4(), "title": "体检", "date": "2027-01-10", "time": "09:30", "remindBeforeDays": 1.0, "note": "", "done": false, "createdAt": ts, "updatedAt": ts}
	for k, v := range over {
		m[k] = v
	}
	b.Reminders = append(b.Reminders, m)
	return m
}

func TestSyncFlowAndIsolation(t *testing.T) {
	srv, _ := newTestServer(t)
	tokA := registerUser(t, srv, "userA", "c1@example.com")["access"].(string)
	tokB := registerUser(t, srv, "userB", "c2@example.com")["access"].(string)

	// 空
	st, r := doReq(t, srv, "GET", "/api/sync", tokA, nil)
	if st != 200 || r["revision"].(float64) != 0 || r["data"] != nil {
		t.Fatalf("empty sync: %d %v", st, r)
	}
	// 首次上传（含 v5 的周期账单与提醒）
	b1 := mkBody()
	item := addItemT(&b1, map[string]any{"name": "锻炼"})
	addLogT(&b1, item["id"].(string), nil)
	addRecurringT(&b1, nil)
	addReminderT(&b1, nil)
	st, r = doReq(t, srv, "PUT", "/api/sync", tokA, map[string]any{"baseRevision": 0, "data": b1.toAny()})
	if st != 200 || r["revision"].(float64) != 1 {
		t.Fatalf("first put: %d %v", st, r)
	}
	// 另一用户看不到
	st, r = doReq(t, srv, "GET", "/api/sync", tokB, nil)
	if st != 200 || r["revision"].(float64) != 0 || r["data"] != nil {
		t.Fatalf("isolation failed: %d %v", st, r)
	}
	// 正常递增
	b2 := mkBody()
	addItemT(&b2, map[string]any{"name": "阅读"})
	st, r = doReq(t, srv, "PUT", "/api/sync", tokA, map[string]any{"baseRevision": 1, "data": b2.toAny()})
	if st != 200 || r["revision"].(float64) != 2 || r["merged"] == true {
		t.Fatalf("second put: %d %v", st, r)
	}
	// GET 返回最新（含 v5 字段）
	st, r = doReq(t, srv, "GET", "/api/sync", tokA, nil)
	if st != 200 || r["revision"].(float64) != 2 {
		t.Fatalf("get latest: %d %v", st, r)
	}
	if data, _ := r["data"].(map[string]any); data["recurring"] == nil || data["reminders"] == nil {
		t.Fatalf("v5 collections missing: %v", r["data"])
	}
	// 非法数据被拒 422
	bad := b2.toAny()
	bad["items"] = []any{map[string]any{"id": "x", "name": "", "type": "check"}}
	st, r = doReq(t, srv, "PUT", "/api/sync", tokA, map[string]any{"baseRevision": 2, "data": bad})
	if st != 422 || r["code"] != "VALIDATION_FAILED" {
		t.Fatalf("invalid data should 422: %d %v", st, r)
	}
	// 过大的 baseRevision 冲突
	st, r = doReq(t, srv, "PUT", "/api/sync", tokA, map[string]any{"baseRevision": 99, "data": b2.toAny()})
	if st != 409 || r["code"] != "CONFLICT" {
		t.Fatalf("base>rev should 409: %d %v", st, r)
	}
}

func TestSyncThreeWayMerge(t *testing.T) {
	srv, _ := newTestServer(t)
	access := registerUser(t, srv, "merger", "m@example.com")["access"].(string)

	// base（rev 1）：两个事项 + 一条记录 + 周期账单 + 提醒
	base := mkBody()
	sharedItem := addItemT(&base, map[string]any{"name": "体重", "type": "number", "unit": "kg"})
	keepItem := addItemT(&base, map[string]any{"name": "饮水", "type": "number", "unit": "杯"})
	delItem := addItemT(&base, map[string]any{"name": "跑步", "type": "check"})
	log1 := addLogT(&base, sharedItem["id"].(string), map[string]any{"value": 70.0})
	addRecurringT(&base, map[string]any{"name": "房租", "amount": 1500.0})
	addReminderT(&base, map[string]any{"title": "体检"})
	st, r := doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 0, "data": base.toAny()})
	if st != 200 {
		t.Fatalf("base put: %d %v", st, r)
	}

	// 云端改（rev 2）：删除「跑步」、新增「睡眠」、改记录为 71（较旧 updatedAt）、改提醒时间
	cloud := likeState(base)
	cloud.Items = []any{cloneMap(sharedItem), cloneMap(keepItem), map[string]any{"id": uuidV4(), "name": "睡眠", "type": "number", "unit": "小时", "active": true, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())}}
	cloudLog := cloneMap(log1)
	cloudLog["value"] = 71.0
	cloudLog["updatedAt"] = float64(nowMs() - 5000)
	cloud.Logs = []any{cloudLog}
	cloud.Recurring = cloneSlice(base.Recurring)
	cloud.Reminders = cloneSlice(base.Reminders)
	remCloud := cloud.Reminders[0].(map[string]any)
	remCloud["time"] = "10:00"
	remCloud["updatedAt"] = float64(nowMs() - 5000)
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 1, "data": cloud.toAny()})
	if st != 200 || r["revision"].(float64) != 2 {
		t.Fatalf("cloud put: %d %v", st, r)
	}
	_ = delItem

	// 本地改（基于 rev 1）：保留「跑步」、新增「阅读」、同一记录改 72（较新）、改周期账单金额、新增一条提醒、改分类名
	local := likeState(base)
	local.Items = []any{cloneMap(sharedItem), cloneMap(keepItem), cloneMap(delItem), map[string]any{"id": uuidV4(), "name": "阅读", "type": "check", "unit": "", "active": true, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())}}
	localLog := cloneMap(log1)
	localLog["value"] = 72.0
	localLog["updatedAt"] = float64(nowMs())
	local.Logs = []any{localLog}
	local.Recurring = cloneSlice(base.Recurring)
	recLocal := local.Recurring[0].(map[string]any)
	recLocal["amount"] = 1800.0
	recLocal["updatedAt"] = float64(nowMs())
	local.Reminders = append(cloneSlice(base.Reminders), map[string]any{"id": uuidV4(), "title": "交材料", "date": "2027-02-01", "time": "10:00", "done": false, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())})
	cat0 := local.Categories[0].(map[string]any)
	cat0["name"] = "吃饭"
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 1, "data": local.toAny()})
	if st != 200 || r["revision"].(float64) != 3 || r["merged"] != true {
		t.Fatalf("stale put merge: %d %v", st, r)
	}
	data, _ := json.Marshal(r["data"])
	var obj any
	_ = json.Unmarshal(data, &obj)
	m, _ := asObject(obj)
	merged := stateBodyFromObj(m)

	names := map[string]any{}
	for _, raw := range merged.Items {
		it := raw.(map[string]any)
		names[it["name"].(string)] = it["id"]
	}
	if _, ok := names["跑步"]; ok {
		t.Fatalf("云端删除应传播给未改动的本地：%v", names)
	}
	for _, want := range []string{"体重", "饮水", "睡眠", "阅读"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("合并后缺少事项 %s：%v", want, names)
		}
	}
	if len(merged.Logs) != 1 {
		t.Fatalf("合并后记录数=%d", len(merged.Logs))
	}
	if v, _ := isFiniteNumber(merged.Logs[0].(map[string]any)["value"]); v != 72 {
		t.Fatalf("同一记录冲突应取较新的本地 72，实际 %v", v)
	}
	if merged.Categories[0].(map[string]any)["name"] != "吃饭" {
		t.Fatalf("单边分类修改应保留：%v", merged.Categories[0])
	}
	if len(merged.Recurring) != 1 || merged.Recurring[0].(map[string]any)["name"] != "房租" {
		t.Fatalf("周期账单合并异常：%v", merged.Recurring)
	}
	if v, _ := isFiniteNumber(merged.Recurring[0].(map[string]any)["amount"]); v != 1800 {
		t.Fatalf("周期账单单边修改应保留：%v", merged.Recurring[0])
	}
	if len(merged.Reminders) != 2 {
		t.Fatalf("提醒合并后应有 2 条（云端改时间 + 本地新增），实际 %v", merged.Reminders)
	}
	for _, raw := range merged.Reminders {
		rem := raw.(map[string]any)
		if rem["title"] == "体检" && rem["time"] != "10:00" {
			t.Fatalf("提醒单边修改应保留云端时间：%v", rem)
		}
	}
	if r["conflicts"] == nil || len(r["conflicts"].([]any)) == 0 {
		t.Fatalf("应返回冲突列表：%v", r["conflicts"])
	}
	if err := validateState(merged.toAny(), "", time.Now()); err != nil {
		t.Fatalf("merged state invalid: %v", err)
	}

	// 首次登录合并冲突（base 0 但云端有数据）→ 409 FIRST_SYNC_CONFLICT 且带云端数据
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 0, "data": mkBody().toAny()})
	if st != 409 || r["code"] != "FIRST_SYNC_CONFLICT" || r["data"] == nil {
		t.Fatalf("first sync conflict: %d %v", st, r)
	}
}

func TestHistoryRetention(t *testing.T) {
	srv, app := newTestServer(t)
	access := registerUser(t, srv, "hist", "h@example.com")["access"].(string)
	b := mkBody()
	addItemT(&b, map[string]any{"name": "事项一"})
	for i := 1; i <= 35; i++ {
		st, r := doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": i - 1, "data": b.toAny()})
		if st != 200 || r["revision"].(float64) != float64(i) {
			t.Fatalf("put %d: %d %v", i, st, r)
		}
	}
	var cnt int
	if err := app.db.QueryRow("SELECT COUNT(*) FROM sync_history WHERE revision<=?", 50).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt > historyKeep {
		t.Fatalf("历史应只保留最近 %d 版，实际 %d", historyKeep, cnt)
	}
	if cnt == 0 {
		t.Fatal("历史不应为空")
	}
}

func TestLegacySchemaDroppedOnOpen(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE users"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE users(id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL, status TEXT NOT NULL, created_at INTEGER NOT NULL, last_login_at INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users(id,email,password_hash,status,created_at) VALUES('u1','old@example.com','x','active',1)`); err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec("PRAGMA user_version=0")
	_ = db.Close()
	// 重新打开：旧表被重建并留下 .v1.bak 备份，旧行不再存在
	db2, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var n int
	if err := db2.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil {
		t.Fatalf("users table should exist: %v", err)
	}
	if n != 0 {
		t.Fatalf("legacy rows should be dropped, got %d", n)
	}
	if _, err := db2.Exec("SELECT username, username_lower, plan, avatar_file FROM users LIMIT 1"); err != nil {
		t.Fatalf("new schema columns missing: %v", err)
	}
	if _, err := os.Stat(dbPath + ".v1.bak"); err != nil {
		t.Fatalf("legacy backup should exist: %v", err)
	}
}
