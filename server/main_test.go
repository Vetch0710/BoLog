package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*httptest.Server, *App) {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := Config{JWTSecret: "test-secret", Dev: true, MaxBody: 20 << 20, Version: serverVersion}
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

func signup(t *testing.T, srv *httptest.Server, email string) map[string]any {
	t.Helper()
	st, r := doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"email": email, "agree": true})
	if st != 200 || r["ok"] != true {
		t.Fatalf("register %s: %d %v", email, st, r)
	}
	code, _ := r["devCode"].(string)
	st, r = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": email, "code": code})
	if st != 200 || r["ok"] != true {
		t.Fatalf("verify-code %s: %d %v", email, st, r)
	}
	ticket, _ := r["ticket"].(string)
	st, r = doReq(t, srv, "POST", "/api/auth/register/complete", "", map[string]any{"ticket": ticket, "password": testPw, "device": "test"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("complete %s: %d %v", email, st, r)
	}
	return r
}

func mkBody() stateBody {
	return createInitialState(nowMs())
}

/** 与 base 共用同一批分类 ID（真实多端数据来自同一份同步文档） */
func likeState(base stateBody) stateBody {
	b := createInitialState(nowMs())
	b.Categories = cloneSlice(base.Categories)
	return b
}

func cloneSlice(in []any) []any {
	b, _ := json.Marshal(in)
	var out []any
	_ = json.Unmarshal(b, &out)
	return out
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

func TestAuthLifecycle(t *testing.T) {
	srv, _ := newTestServer(t)
	// 未同意协议
	st, r := doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"email": "a@example.com", "agree": false})
	if st != 400 || r["code"] != "AGREE_REQUIRED" {
		t.Fatalf("agree required: %d %v", st, r)
	}
	// 邮箱格式
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"email": "not-an-email", "agree": true})
	if st != 400 || r["code"] != "INVALID_EMAIL" {
		t.Fatalf("invalid email: %d %v", st, r)
	}
	// 第一步：提交邮箱，发送验证码（大小写与空格归一化）
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"email": "A@Example.com ", "agree": true})
	if st != 200 || r["devCode"] == nil {
		t.Fatalf("register step1: %d %v", st, r)
	}
	// 待验证账号 / 不存在的邮箱：与密码错误统一提示（防枚举）
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "a@example.com", "password": testPw})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" || r["error"] != "邮箱或密码不正确" {
		t.Fatalf("pending login: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "nobody@example.com", "password": testPw})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" || r["error"] != "邮箱或密码不正确" {
		t.Fatalf("unknown login: %d %v", st, r)
	}
	// 待验证邮箱重复提交注册 → 重发验证码
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"email": "a@example.com", "agree": true})
	if st != 200 || r["devCode"] == nil {
		t.Fatalf("resend via register: %d %v", st, r)
	}
	code := r["devCode"].(string)
	// 验证码分支：格式错误 / 错误码 / 不存在邮箱
	st, r = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "a@example.com", "code": "12ab"})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("bad code format: %d %v", st, r)
	}
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	st, r = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "a@example.com", "code": wrong})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("wrong code: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "ghost@example.com", "code": code})
	if st != 400 || r["code"] != "CODE_INVALID" || r["error"] != "验证码不正确或已过期，请重新获取" {
		t.Fatalf("verify unknown email: %d %v", st, r)
	}
	// 正确验证码 → 工单
	st, r = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "a@example.com", "code": code})
	if st != 200 || r["ok"] != true {
		t.Fatalf("verify-code: %d %v", st, r)
	}
	ticket, _ := r["ticket"].(string)
	// 同一验证码再次使用 → 已失效
	st, r = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "a@example.com", "code": code})
	if st != 400 || r["code"] != "CODE_INVALID" {
		t.Fatalf("verify-code reuse: %d %v", st, r)
	}
	// 设置密码分支：无效工单 / 过短 / 无大写 / 无小写
	st, r = doReq(t, srv, "POST", "/api/auth/register/complete", "", map[string]any{"ticket": "bad.ticket", "password": testPw})
	if st != 400 || r["code"] != "TICKET_INVALID" {
		t.Fatalf("bad ticket: %d %v", st, r)
	}
	for _, weak := range []string{"Ab1", "password123", "PASSWORD123"} {
		st, r = doReq(t, srv, "POST", "/api/auth/register/complete", "", map[string]any{"ticket": ticket, "password": weak})
		if st != 400 || r["code"] != "WEAK_PASSWORD" {
			t.Fatalf("weak password %q: %d %v", weak, st, r)
		}
	}
	// 合法密码 → 激活并直接返回令牌
	st, r = doReq(t, srv, "POST", "/api/auth/register/complete", "", map[string]any{"ticket": ticket, "password": testPw, "device": "test-pc"})
	if st != 200 || r["access"] == nil || r["refresh"] == nil {
		t.Fatalf("complete: %d %v", st, r)
	}
	access := r["access"].(string)
	refresh := r["refresh"].(string)
	// 工单重复使用 → 已注册
	st, r = doReq(t, srv, "POST", "/api/auth/register/complete", "", map[string]any{"ticket": ticket, "password": testPw})
	if st != 409 || r["code"] != "EMAIL_TAKEN" {
		t.Fatalf("complete twice: %d %v", st, r)
	}
	// me
	st, r = doReq(t, srv, "GET", "/api/me", access, nil)
	if st != 200 || r["user"].(map[string]any)["email"] != "a@example.com" {
		t.Fatalf("me: %d %v", st, r)
	}
	// 错误密码登录 → 与未注册/未验证统一提示
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "a@example.com", "password": "WrongPass1"})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" {
		t.Fatalf("wrong password login: %d %v", st, r)
	}
	// 正确登录
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "a@example.com", "password": testPw, "device": "pc2"})
	if st != 200 {
		t.Fatalf("login: %d %v", st, r)
	}
	refresh2 := r["refresh"].(string)
	// 刷新会轮换 refresh token
	st, r = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh2})
	if st != 200 || r["refresh"] == refresh2 {
		t.Fatalf("refresh: %d %v", st, r)
	}
	newRefresh := r["refresh"].(string)
	st, _ = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh2})
	if st != 401 {
		t.Fatalf("old refresh should be invalid after rotation: %d", st)
	}
	// 登出后 refresh 失效
	st, _ = doReq(t, srv, "POST", "/api/auth/logout", "", map[string]any{"refreshToken": newRefresh})
	if st != 200 {
		t.Fatalf("logout: %d", st)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": newRefresh})
	if st != 401 {
		t.Fatalf("logged out refresh should 401: %d", st)
	}
	// 未授权访问
	st, _ = doReq(t, srv, "GET", "/api/sync", "", nil)
	if st != 401 {
		t.Fatalf("no auth sync should 401: %d", st)
	}
	// 已激活邮箱再次注册
	st, r = doReq(t, srv, "POST", "/api/auth/register", "", map[string]any{"email": "a@example.com", "agree": true})
	if st != 409 || r["code"] != "EMAIL_TAKEN" {
		t.Fatalf("duplicate active email: %d %v", st, r)
	}
	// 已激活邮箱请求重发：统一成功文案、不发信（防枚举）
	st, r = doReq(t, srv, "POST", "/api/auth/resend", "", map[string]any{"email": "a@example.com"})
	if st != 200 || r["ok"] != true || r["devCode"] != nil {
		t.Fatalf("resend active: %d %v", st, r)
	}
	_ = refresh
}

func TestForgotResetAndDelete(t *testing.T) {
	srv, _ := newTestServer(t)
	sess := signup(t, srv, "b@example.com")
	access := sess["access"].(string)
	refresh := sess["refresh"].(string)

	// 未注册邮箱找回 → 与已注册邮箱统一成功文案、不发信（防枚举）
	st, r := doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "nobody@example.com"})
	if st != 200 || r["ok"] != true || r["devCode"] != nil || r["message"] != forgotUnifiedMsg {
		t.Fatalf("forgot unknown: %d %v", st, r)
	}
	// 未注册邮箱走重置接口 → 与验证码错误统一提示
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "nobody@example.com", "code": "123456", "newPassword": "NewPassword456"})
	if st != 400 || r["code"] != "CODE_INVALID" || r["error"] != codeUnifiedMsg {
		t.Fatalf("reset unknown email: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "b@example.com"})
	if st != 200 || r["devCode"] == nil {
		t.Fatalf("forgot: %d %v", st, r)
	}
	code := r["devCode"].(string)
	wrong := "111111"
	if code == wrong {
		wrong = "472425"
	}
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "b@example.com", "code": wrong, "newPassword": "NewPassword456"})
	if st != 400 || r["code"] != "CODE_INVALID" || r["error"] != codeUnifiedMsg {
		t.Fatalf("reset wrong code: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "b@example.com", "code": code, "newPassword": "newpassword456"})
	if st != 400 || r["code"] != "WEAK_PASSWORD" {
		t.Fatalf("reset weak password: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "b@example.com", "code": code, "newPassword": "NewPassword456"})
	if st != 200 {
		t.Fatalf("reset: %d %v", st, r)
	}
	// 旧密码失败（统一提示），新密码成功；重置后旧 refresh 全部被吊销
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "b@example.com", "password": testPw})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" {
		t.Fatalf("old password should fail with INVALID_CREDENTIALS: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "b@example.com", "password": "NewPassword456"})
	if st != 200 {
		t.Fatalf("new password login: %d %v", st, r)
	}
	st, _ = doReq(t, srv, "POST", "/api/auth/refresh", "", map[string]any{"refreshToken": refresh})
	if st != 401 {
		t.Fatalf("refresh should be revoked after reset: %d", st)
	}
	access = r["access"].(string)

	// 账号注销：密码错误被拒，正确后数据清空且不能再登录
	st, _ = doReq(t, srv, "POST", "/api/account/delete", access, map[string]any{"password": "wrong"})
	if st != 403 {
		t.Fatalf("delete wrong pw: %d", st)
	}
	st, r = doReq(t, srv, "POST", "/api/account/delete", access, map[string]any{"password": "NewPassword456"})
	if st != 200 {
		t.Fatalf("delete: %d %v", st, r)
	}
	st, _ = doReq(t, srv, "GET", "/api/me", access, nil)
	if st != 401 {
		t.Fatalf("token after delete should 401: %d", st)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "b@example.com", "password": "NewPassword456"})
	if st != 401 || r["code"] != "INVALID_CREDENTIALS" {
		t.Fatalf("login after delete should be INVALID_CREDENTIALS: %d %v", st, r)
	}
}

const (
	forgotUnifiedMsg = "如果该邮箱已注册，重置验证码已发送，请查收邮箱"
	codeUnifiedMsg   = "验证码不正确或已过期，请重新获取"
)

func TestAuthNoEnumeration(t *testing.T) {
	srv, _ := newTestServer(t)
	signup(t, srv, "victim@example.com")
	signup(t, srv, "other@example.com")

	// 登录：不存在的邮箱 与 已注册邮箱+错误密码 响应完全一致
	st1, r1 := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "ghost@example.com", "password": "Password123"})
	st2, r2 := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "victim@example.com", "password": "WrongPass1"})
	if st1 != 401 || st2 != 401 || r1["code"] != "INVALID_CREDENTIALS" || r2["code"] != "INVALID_CREDENTIALS" || r1["error"] != r2["error"] {
		t.Fatalf("login responses differ: %d %v | %d %v", st1, r1, st2, r2)
	}

	// 找回密码：不存在 / 已注册 响应完全一致（仅已注册真正发码）
	st1, r1 = doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "ghost2@example.com"})
	st2, r2 = doReq(t, srv, "POST", "/api/auth/forgot", "", map[string]any{"email": "victim@example.com"})
	if st1 != 200 || st2 != 200 || r1["message"] != forgotUnifiedMsg || r2["message"] != forgotUnifiedMsg {
		t.Fatalf("forgot responses differ: %d %v | %d %v", st1, r1, st2, r2)
	}
	if r1["devCode"] != nil || r2["devCode"] == nil {
		t.Fatalf("forgot should only issue code for registered: %v | %v", r1, r2)
	}
	resetCode := r2["devCode"].(string)

	// 重置 / 验证码校验：未知邮箱与已注册邮箱的错误码响应一致
	st1, r1 = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "ghost2@example.com", "code": "123456", "newPassword": "Password456"})
	st2, r2 = doReq(t, srv, "POST", "/api/auth/reset", "", map[string]any{"email": "victim@example.com", "code": "000000", "newPassword": "Password456"})
	if st1 != 400 || st2 != 400 || r1["code"] != "CODE_INVALID" || r2["code"] != "CODE_INVALID" || r1["error"] != codeUnifiedMsg || r2["error"] != codeUnifiedMsg {
		t.Fatalf("reset responses differ: %d %v | %d %v", st1, r1, st2, r2)
	}
	_ = resetCode
	st1, r1 = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "ghost2@example.com", "code": "123456"})
	st2, r2 = doReq(t, srv, "POST", "/api/auth/verify-code", "", map[string]any{"email": "victim@example.com", "code": "123456"})
	if st1 != 400 || st2 != 400 || r1["code"] != "CODE_INVALID" || r2["code"] != "CODE_INVALID" || r1["error"] != codeUnifiedMsg || r2["error"] != codeUnifiedMsg {
		t.Fatalf("verify-code responses differ: %d %v | %d %v", st1, r1, st2, r2)
	}

	// 重发验证码：未知 / 已注册 响应一致
	st1, r1 = doReq(t, srv, "POST", "/api/auth/resend", "", map[string]any{"email": "ghost2@example.com"})
	st2, r2 = doReq(t, srv, "POST", "/api/auth/resend", "", map[string]any{"email": "victim@example.com"})
	if st1 != 200 || st2 != 200 || r1["message"] != r2["message"] || r1["devCode"] != nil || r2["devCode"] != nil {
		t.Fatalf("resend responses differ: %d %v | %d %v", st1, r1, st2, r2)
	}

	// 同一邮箱 15 分钟内失败满 5 次后锁定（即使密码正确也 429）；其他邮箱不受影响
	for i := 0; i < 4; i++ {
		st, r := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "victim@example.com", "password": "WrongPass1"})
		if st != 401 || r["code"] != "INVALID_CREDENTIALS" {
			t.Fatalf("fail attempt %d: %d %v", i+1, st, r)
		}
	}
	st, r := doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "victim@example.com", "password": "Password123"})
	if st != 429 || r["code"] != "RATE_LIMIT" {
		t.Fatalf("locked email should 429: %d %v", st, r)
	}
	st, r = doReq(t, srv, "POST", "/api/auth/login", "", map[string]any{"email": "other@example.com", "password": "Password123"})
	if st != 200 || r["ok"] != true {
		t.Fatalf("other email should still login: %d %v", st, r)
	}
}

func TestSyncFlowAndIsolation(t *testing.T) {
	srv, _ := newTestServer(t)
	tokA := signup(t, srv, "c1@example.com")["access"].(string)
	tokB := signup(t, srv, "c2@example.com")["access"].(string)

	// 空
	st, r := doReq(t, srv, "GET", "/api/sync", tokA, nil)
	if st != 200 || r["revision"].(float64) != 0 || r["data"] != nil {
		t.Fatalf("empty sync: %d %v", st, r)
	}
	// 首次上传
	b1 := mkBody()
	item := addItemT(&b1, map[string]any{"name": "锻炼"})
	addLogT(&b1, item["id"].(string), nil)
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
	// 越权读写 B 的数据（用 B 的 token 覆盖不到 A）
	st, r = doReq(t, srv, "GET", "/api/sync", tokB, nil)
	if r["data"] != nil {
		t.Fatalf("B got A data: %v", r)
	}
	// GET 返回最新
	st, r = doReq(t, srv, "GET", "/api/sync", tokA, nil)
	if st != 200 || r["revision"].(float64) != 2 {
		t.Fatalf("get latest: %d %v", st, r)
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
	access := signup(t, srv, "m@example.com")["access"].(string)

	// base（rev 1）：两个事项 + 一条记录
	base := mkBody()
	sharedItem := addItemT(&base, map[string]any{"name": "体重", "type": "number", "unit": "kg"})
	keepItem := addItemT(&base, map[string]any{"name": "饮水", "type": "number", "unit": "杯"})
	delItem := addItemT(&base, map[string]any{"name": "跑步", "type": "check"})
	log1 := addLogT(&base, sharedItem["id"].(string), map[string]any{"value": 70.0})
	st, r := doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 0, "data": base.toAny()})
	if st != 200 {
		t.Fatalf("base put: %d %v", st, r)
	}

	// 云端改（rev 2）：体重记录改 71（较旧 updatedAt），删除「跑步」，新增「睡眠」
	cloud := likeState(base)
	cloud.Items = []any{}
	cloud.Logs = []any{}
	cloud.Items = append(cloud.Items, cloneMap(sharedItem), cloneMap(keepItem))
	cloud.Items = append(cloud.Items, map[string]any{"id": uuidV4(), "name": "睡眠", "type": "number", "unit": "小时", "active": true, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())})
	cloudLog := cloneMap(log1)
	cloudLog["value"] = 71.0
	cloudLog["updatedAt"] = float64(nowMs() - 5000)
	cloud.Logs = append(cloud.Logs, cloudLog)
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 1, "data": cloud.toAny()})
	if st != 200 || r["revision"].(float64) != 2 {
		t.Fatalf("cloud put: %d %v", st, r)
	}
	_ = delItem

	// 本地改（基于 rev 1）：同一记录改 72（更新 updatedAt 较新），保留「跑步」，新增「阅读」，改分类隐藏
	local := likeState(base)
	local.Items = []any{}
	local.Logs = []any{}
	local.Items = append(local.Items, cloneMap(sharedItem), cloneMap(keepItem), cloneMap(delItem))
	local.Items = append(local.Items, map[string]any{"id": uuidV4(), "name": "阅读", "type": "check", "unit": "", "active": true, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())})
	localLog := cloneMap(log1)
	localLog["value"] = 72.0
	localLog["updatedAt"] = float64(nowMs())
	local.Logs = append(local.Logs, localLog)
	// 把第一个分类改名（云端未改 → 取本地）
	cat0 := local.Categories[0].(map[string]any)
	cat0["name"] = "吃饭"
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 1, "data": local.toAny()})
	if st != 200 || r["revision"].(float64) != 3 || r["merged"] != true {
		t.Fatalf("stale put merge: %d %v", st, r)
	}
	mergedRaw := r["data"]
	data, _ := json.Marshal(mergedRaw)
	var merged stateBody
	var obj any
	_ = json.Unmarshal(data, &obj)
	m, _ := asObject(obj)
	merged = stateBodyFromObj(m)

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
	// 同一记录两边改：本地 updatedAt 较新 → 72
	if len(merged.Logs) != 1 {
		t.Fatalf("合并后记录数=%d", len(merged.Logs))
	}
	if v, _ := isFiniteNumber(merged.Logs[0].(map[string]any)["value"]); v != 72 {
		t.Fatalf("同一记录冲突应取较新的本地 72，实际 %v", v)
	}
	// 分类改名保留
	if merged.Categories[0].(map[string]any)["name"] != "吃饭" {
		t.Fatalf("单边分类修改应保留：%v", merged.Categories[0])
	}
	if r["conflicts"] == nil || len(r["conflicts"].([]any)) == 0 {
		t.Fatalf("应返回冲突列表：%v", r["conflicts"])
	}
	// 校验合并结果合法
	if err := validateState(merged.toAny(), "", time.Now()); err != nil {
		t.Fatalf("merged state invalid: %v", err)
	}

	// 首次登录合并冲突（base 0 但云端有数据）→ 409 FIRST_SYNC_CONFLICT 且带云端数据
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 0, "data": mkBody().toAny()})
	if st != 409 || r["code"] != "FIRST_SYNC_CONFLICT" || r["data"] == nil {
		t.Fatalf("first sync conflict: %d %v", st, r)
	}
	// 历史缺失（base=2 存在但有截断？用一个不存在但小于当前且非 0 的版本模拟：先写很多版触发保留 30 版）
	// 简单：直接请求 baseRevision=1 仍应可合并；历史清理校验交给历史保留逻辑测试
	st, r = doReq(t, srv, "PUT", "/api/sync", access, map[string]any{"baseRevision": 1, "data": merged.toAny()})
	if st != 200 {
		t.Fatalf("merge with old base 1: %d %v", st, r)
	}
}

func cloneMap(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	// 保留数字为 float64
	for k, v := range out {
		_ = k
		_ = v
	}
	return out
}

func TestHistoryRetention(t *testing.T) {
	srv, app := newTestServer(t)
	access := signup(t, srv, "h@example.com")["access"].(string)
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
