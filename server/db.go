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
	AvatarDir  string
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
	// 网页版（手机临时版）等浏览器端调用的跨域来源白名单
	CORSOrigins []string
	// Web Push（系统通知）
	VAPIDPublic  string
	VAPIDPrivate string
	VAPIDSub     string
	PushDisabled bool
	PushTickSec  int
}

type App struct {
	db   *sql.DB
	cfg  Config
	rlMu sync.Mutex
	rl   map[string][]int64

	loginMu    sync.Mutex
	loginFails map[string][]int64 // "id:<账号标识>" / "i:<ip>" -> 失败时间戳（登录失败退避）

	codeMu    sync.Mutex
	lastCodes map[string]string // "purpose|target" -> code（仅 Dev 调试接口用）

	pushMu   sync.Mutex
	vapid    *vapidKeys
	pushHTTP *http.Client // 测试可注入；nil 时用默认 15s 超时的客户端
}

const dbSchemaVersion = 4

/**
 * 打开数据库并建表。
 * v2.0 启用了全新账号体系（用户名 + 邮箱身份），v1.2 邮件账号体系作废：
 * 检测到旧库（user_version < 2）时先把原库文件备份为 <path>.v1.bak，再重建表结构。
 */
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
	if err := migrateDB(db, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func migrateDB(db *sql.DB, path string) error {
	var ver int
	if err := db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if ver >= dbSchemaVersion {
		return nil
	}
	if ver < 2 {
		if _, err := os.Stat(path); err == nil {
			// 旧账号数据按约定不再保留，但仍先留一份原库备份，便于回滚。
			// 旧库是 WAL 模式，数据可能还在 -wal 里：先 checkpoint 落盘再复制，避免备份成空壳。
			_, _ = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
			if _, e := os.Stat(path + ".v1.bak"); os.IsNotExist(e) {
				_ = copyFile(path, path+".v1.bak")
				if fi, e2 := os.Stat(path + "-wal"); e2 == nil && fi.Size() > 0 {
					_ = copyFile(path+"-wal", path+".v1.bak-wal")
				}
			}
		}
		for _, t := range []string{"users", "email_tokens", "devices", "sync_docs", "sync_history", "releases"} {
			if _, err := db.Exec("DROP TABLE IF EXISTS " + t); err != nil {
				return fmt.Errorf("drop legacy %s: %w", t, err)
			}
		}
	}
	schema := []string{
		`CREATE TABLE IF NOT EXISTS users(
			id TEXT PRIMARY KEY,
			username TEXT NOT NULL,
			username_lower TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			plan TEXT NOT NULL DEFAULT 'free',
			status TEXT NOT NULL DEFAULT 'active',
			avatar_file TEXT NOT NULL DEFAULT '',
			avatar_ver INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			last_login_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS identities(
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			value TEXT NOT NULL,
			verified_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			UNIQUE(kind, value))`,
		`CREATE INDEX IF NOT EXISTS idx_identities_user ON identities(user_id)`,
		`CREATE TABLE IF NOT EXISTS verification_codes(
			id TEXT PRIMARY KEY,
			target TEXT NOT NULL,
			purpose TEXT NOT NULL,
			code_hash TEXT NOT NULL,
			expires_at INTEGER NOT NULL,
			used_at INTEGER NOT NULL DEFAULT 0,
			attempts INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_codes_target ON verification_codes(target, purpose, created_at)`,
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
		// Web Push：推送订阅（一个用户可多个设备）、已推送去重记录、键值配置（VAPID 密钥等）
		`CREATE TABLE IF NOT EXISTS push_subscriptions(
			endpoint TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			device_id TEXT NOT NULL DEFAULT '',
			p256dh TEXT NOT NULL,
			auth TEXT NOT NULL,
			tz_offset INTEGER NOT NULL DEFAULT 480,
			bill_days INTEGER NOT NULL DEFAULT 7,
			event_days INTEGER NOT NULL DEFAULT 1,
			bill_remind INTEGER NOT NULL DEFAULT 1,
			item_remind INTEGER NOT NULL DEFAULT 1,
			ua TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			fail_count INTEGER NOT NULL DEFAULT 0,
			last_ok_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS idx_push_user ON push_subscriptions(user_id)`,
		`CREATE TABLE IF NOT EXISTS push_sent(
			endpoint TEXT NOT NULL,
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			item_key TEXT NOT NULL,
			sent_at INTEGER NOT NULL,
			PRIMARY KEY(endpoint, day, item_key))`,
		`CREATE INDEX IF NOT EXISTS idx_push_sent_time ON push_sent(sent_at)`,
		`CREATE TABLE IF NOT EXISTS app_kv(k TEXT PRIMARY KEY, v TEXT NOT NULL)`,
	}
	for _, q := range schema {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	if ver >= 3 && ver < 4 {
		// v3 → v4：推送订阅增加两类提醒的总开关（1 = 开启，默认都开）
		for _, q := range []string{
			"ALTER TABLE push_subscriptions ADD COLUMN bill_remind INTEGER NOT NULL DEFAULT 1",
			"ALTER TABLE push_subscriptions ADD COLUMN item_remind INTEGER NOT NULL DEFAULT 1",
		} {
			if _, err := db.Exec(q); err != nil {
				return fmt.Errorf("migrate v4: %w", err)
			}
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version=%d", dbSchemaVersion)); err != nil {
		return fmt.Errorf("set user_version: %w", err)
	}
	return nil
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
	// 定期清理长时间无访问的键，避免大量随机 IP/账号把内存撑大（最大窗口为 1 小时）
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

func (a *App) rememberCode(purpose, target, code string) {
	a.codeMu.Lock()
	defer a.codeMu.Unlock()
	if a.lastCodes == nil {
		a.lastCodes = map[string]string{}
	}
	a.lastCodes[purpose+"|"+target] = code
}

func (a *App) lastCode(purpose, target string) string {
	a.codeMu.Lock()
	defer a.codeMu.Unlock()
	return a.lastCodes[purpose+"|"+target]
}
