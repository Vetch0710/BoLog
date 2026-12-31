package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// 网页版（手机临时版）跨域白名单：官网来源放行、未知来源拒绝；dev 模式放行本机 localhost
func TestCORS(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cors.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := Config{JWTSecret: "test-secret", MaxBody: 20 << 20, Version: serverVersion, DBPath: dbPath, CORSOrigins: []string{"https://bobobo.cyou", "https://www.bobobo.cyou"}}
	srv := httptest.NewServer(newApp(db, cfg).routes())
	t.Cleanup(srv.Close)

	do := func(method, path, origin string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}

	// 白名单来源：预检 + 实际请求都带跨域头
	resp := do("OPTIONS", "/api/auth/login", "https://bobobo.cyou")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://bobobo.cyou" {
		t.Fatalf("preflight ACAO = %q", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Headers"); got == "" || resp.Header.Get("Access-Control-Allow-Methods") == "" {
		t.Fatalf("preflight missing allow headers/methods: %v", resp.Header)
	}
	resp = do("GET", "/api/health", "https://bobobo.cyou")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Access-Control-Allow-Origin") != "https://bobobo.cyou" {
		t.Fatalf("health with origin: %d %v", resp.StatusCode, resp.Header)
	}
	if v := resp.Header.Get("Vary"); v == "" {
		t.Fatalf("missing Vary: Origin")
	}

	// 非白名单来源：不返回跨域头，预检直接拒绝
	resp = do("OPTIONS", "/api/auth/login", "https://evil.example")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("evil preflight: %d %q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}
	resp = do("GET", "/api/health", "https://evil.example")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("evil health: %d %q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}

	// dev 模式：本机 localhost 来源放行
	if !originAllowed("http://127.0.0.1:8081", Config{Dev: true}) || !originAllowed("http://localhost:5173", Config{Dev: true}) {
		t.Fatalf("dev localhost origin should be allowed")
	}
	if originAllowed("https://bobobo.cyou.evil.example", Config{CORSOrigins: []string{"https://bobobo.cyou"}}) {
		t.Fatalf("prefix spoof origin should not be allowed")
	}
}

var _ = sql.ErrNoRows
