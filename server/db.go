package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

/** 服务端配置（全部来自环境变量，见 deploy/.env.example） */
type Config struct {
	Addr       string
	DBPath     string
	JWTSecret  string
	SiteDir    string
	InviteCode string
	Dev        bool
	MaxBody    int64
	SMTPHost   string
	SMTPPort   int
	SMTPUser   string
	SMTPPass   string
	SMTPFrom   string
	SMTPSSL    bool
	Version    string
}

type App struct {
	db   *sql.DB
	cfg  Config
	rlMu sync.Mutex
	rl   map[string][]int64

	loginMu    sync.Mutex
	loginFails map[string][]int64 // "e:<email>" / "i:<ip>" -> 失败时间戳（登录失败退避）

	codeMu    sync.Mutex
	lastCodes map[string]string // "kind|email" -> code（仅 Dev 调试接口用）
}

func openDB(path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite %s: %w", pragma, err)
		}
	}
	schema := []string{
		`CREATE TABLE IF NOT EXISTS users(
			id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE, password_hash TEXT NOT NULL,
			status TEXT NOT NULL, created_at INTEGER NOT NULL, last_login_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS email_tokens(
			id TEXT PRIMARY KEY, user_id TEXT NOT NULL, kind TEXT NOT NULL, token_hash TEXT NOT NULL,
			expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS idx_email_tokens_user ON email_tokens(user_id, kind)`,
		`CREATE TABLE IF NOT EXISTS devices(
			id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT NOT NULL, refresh_token_hash TEXT NOT NULL,
			created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, revoked_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS idx_devices_user ON devices(user_id)`,
		`CREATE TABLE IF NOT EXISTS sync_docs(
			user_id TEXT PRIMARY KEY, revision INTEGER NOT NULL, data_json TEXT NOT NULL,
			updated_at INTEGER NOT NULL, size_bytes INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS sync_history(
			user_id TEXT NOT NULL, revision INTEGER NOT NULL, data_json TEXT NOT NULL, created_at INTEGER NOT NULL,
			PRIMARY KEY(user_id, revision))`,
		`CREATE TABLE IF NOT EXISTS releases(
			version TEXT PRIMARY KEY, url TEXT NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL,
			notes TEXT NOT NULL DEFAULT '', mandatory INTEGER NOT NULL DEFAULT 0, min_version TEXT NOT NULL DEFAULT '',
			published_at INTEGER NOT NULL)`,
	}
	for _, q := range schema {
		if _, err := db.Exec(q); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	return db, nil
}

/** 简单的进程内滑动窗口限流（单实例部署够用） */
func (a *App) allow(key string, limit int, window time.Duration) bool {
	now := time.Now().Unix()
	cutoff := now - int64(window.Seconds())
	a.rlMu.Lock()
	defer a.rlMu.Unlock()
	if a.rl == nil {
		a.rl = map[string][]int64{}
	}
	// 定期清理长时间无访问的键，避免大量随机 IP/邮箱把内存撑大（最大窗口为 1 小时）
	if len(a.rl) > 4096 {
		for k, v := range a.rl {
			if len(v) == 0 || v[len(v)-1] <= now-3600 {
				delete(a.rl, k)
			}
		}
	}
	arr := a.rl[key]
	out := arr[:0]
	for _, t := range arr {
		if t > cutoff {
			out = append(out, t)
		}
	}
	if len(out) >= limit {
		a.rl[key] = out
		return false
	}
	a.rl[key] = append(out, now)
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := splitHostPortLoose(r.RemoteAddr)
	// 只有来自本机反向代理（Caddy）的请求才信任转发头；且取 X-Forwarded-For 的最后一项
	// （代理追加的真实对端），防止客户端自带首段伪造 IP 绕过限流
	if err == nil && (host == "127.0.0.1" || host == "::1") {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func splitHostPortLoose(s string) (string, string, error) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return s, "", nil
	}
	return s[:i], s[i+1:], nil
}

// ---------- HTTP 辅助 ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": msg})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	if limit <= 0 {
		limit = 1 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// 拒绝同一请求夹带多个 JSON 值
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("多余的内容")
	}
	return nil
}

func (a *App) rememberCode(kind, email, code string) {
	a.codeMu.Lock()
	defer a.codeMu.Unlock()
	if a.lastCodes == nil {
		a.lastCodes = map[string]string{}
	}
	a.lastCodes[kind+"|"+email] = code
}

func (a *App) lastCode(kind, email string) string {
	a.codeMu.Lock()
	defer a.codeMu.Unlock()
	return a.lastCodes[kind+"|"+email]
}
