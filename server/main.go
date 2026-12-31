package main

import (
	"database/sql"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const serverVersion = "2.0.0"

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(k string, def bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(k)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func loadConfig() Config {
	dev := envBool("BOLOG_DEV", false)
	port := envInt("SMTP_PORT", 465)
	secret := strings.TrimSpace(os.Getenv("BOLOG_JWT_SECRET"))
	if secret == "" {
		if dev {
			secret = "bolog-dev-secret-do-not-use-in-production"
		} else {
			secret = randomHex(32)
			log.Printf("[warn] BOLOG_JWT_SECRET 未设置，本次启动使用随机密钥（重启后登录态失效）；生产请在 /etc/bolog/env 配置")
		}
	}
	siteDir := envOr("BOLOG_SITE_DIR", "site")
	if _, err := os.Stat(siteDir); err != nil {
		siteDir = ""
	}
	dbPath := envOr("BOLOG_DB_PATH", "bolog.db")
	avatarDir := strings.TrimSpace(os.Getenv("BOLOG_AVATAR_DIR"))
	if avatarDir == "" && dbPath != ":memory:" {
		avatarDir = filepath.Join(filepath.Dir(dbPath), "avatars")
	}
	var corsOrigins []string
	for _, o := range strings.Split(envOr("BOLOG_CORS_ORIGINS", "https://bobobo.cyou,https://www.bobobo.cyou"), ",") {
		if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
			corsOrigins = append(corsOrigins, o)
		}
	}
	return Config{
		CORSOrigins:  corsOrigins,
		Addr:         envOr("BOLOG_ADDR", ":8080"),
		DBPath:       dbPath,
		AvatarDir:    avatarDir,
		JWTSecret:    secret,
		SiteDir:      siteDir,
		InviteCode:   strings.TrimSpace(os.Getenv("BOLOG_INVITE_CODE")),
		Dev:          dev,
		MaxBody:      int64(envInt("BOLOG_MAX_MB", 20)) << 20,
		SMTPHost:     strings.TrimSpace(os.Getenv("SMTP_HOST")),
		SMTPPort:     port,
		SMTPUser:     strings.TrimSpace(os.Getenv("SMTP_USER")),
		SMTPPass:     os.Getenv("SMTP_PASS"),
		SMTPFrom:     strings.TrimSpace(os.Getenv("SMTP_FROM")),
		SMTPSSL:      envBool("SMTP_SSL", port == 465),
		Version:      serverVersion,
		VAPIDPublic:  strings.TrimSpace(os.Getenv("BOLOG_VAPID_PUBLIC_KEY")),
		VAPIDPrivate: strings.TrimSpace(os.Getenv("BOLOG_VAPID_PRIVATE_KEY")),
		VAPIDSub:     strings.TrimSpace(os.Getenv("BOLOG_VAPID_SUB")),
		PushDisabled: envBool("BOLOG_PUSH_DISABLED", false),
		PushTickSec:  envInt("BOLOG_PUSH_TICK", 20),
	}
}

func newApp(db *sql.DB, cfg Config) *App {
	return &App{db: db, cfg: cfg, rl: map[string][]int64{}, lastCodes: map[string]string{}}
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", a.hHealth)
	mux.HandleFunc("POST /api/auth/register/code", a.hRegisterCode)
	mux.HandleFunc("POST /api/auth/register", a.hRegister)
	mux.HandleFunc("POST /api/auth/login", a.hLogin)
	mux.HandleFunc("POST /api/auth/refresh", a.hRefresh)
	mux.HandleFunc("POST /api/auth/logout", a.hLogout)
	mux.HandleFunc("POST /api/auth/forgot", a.hForgot)
	mux.HandleFunc("POST /api/auth/reset", a.hReset)
	mux.HandleFunc("GET /api/me", a.hMe)
	mux.HandleFunc("PUT /api/me/username", a.hUpdateUsername)
	mux.HandleFunc("PUT /api/me/password", a.hChangePassword)
	mux.HandleFunc("POST /api/me/email/code", a.hEmailCode)
	mux.HandleFunc("PUT /api/me/email", a.hChangeEmail)
	mux.HandleFunc("POST /api/me/avatar", a.hAvatarUpload)
	mux.HandleFunc("DELETE /api/me/avatar", a.hAvatarDelete)
	mux.HandleFunc("GET /api/me/devices", a.hListDevices)
	mux.HandleFunc("DELETE /api/me/devices/{id}", a.hRevokeDevice)
	mux.HandleFunc("POST /api/account/delete", a.hDeleteAccount)
	mux.HandleFunc("GET /avatars/{uid}", a.hServeAvatar)
	mux.HandleFunc("GET /api/sync", a.hSyncGet)
	mux.HandleFunc("PUT /api/sync", a.hSyncPut)
	mux.HandleFunc("GET /api/push/key", a.hPushKey)
	mux.HandleFunc("POST /api/push/subscribe", a.hPushSubscribe)
	mux.HandleFunc("POST /api/push/unsubscribe", a.hPushUnsubscribe)
	mux.HandleFunc("GET /api/push/status", a.hPushStatus)
	mux.HandleFunc("POST /api/push/test", a.hPushTest)
	mux.HandleFunc("GET /api/dev/last-code", a.hDevLastCode)
	if a.cfg.SiteDir != "" {
		files := http.FileServer(http.Dir(a.cfg.SiteDir))
		mux.Handle("GET /", files)
	} else {
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
	}
	return withCORS(securityHeaders(mux), a.cfg)
}

// withCORS 允许白名单里的浏览器来源（官网手机网页版等）跨域调用 /api/*；
// 桌面客户端走原生 HTTP，不受跨域策略影响；dev 模式额外放行本机 localhost 来源，方便本地联调。
func withCORS(next http.Handler, cfg Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
		if origin != "" && originAllowed(origin, cfg) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept")
			w.Header().Set("Access-Control-Max-Age", "86400")
		}
		if r.Method == http.MethodOptions {
			if origin != "" && originAllowed(origin, cfg) {
				w.WriteHeader(http.StatusNoContent)
			} else {
				w.WriteHeader(http.StatusForbidden)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

func originAllowed(origin string, cfg Config) bool {
	for _, o := range cfg.CORSOrigins {
		if strings.EqualFold(strings.TrimRight(o, "/"), origin) {
			return true
		}
	}
	if cfg.Dev {
		if u, err := url.Parse(origin); err == nil && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") {
			return true
		}
	}
	return false
}

func (a *App) hHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "bolog-api", "version": a.cfg.Version, "time": time.Now().UnixMilli()})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		start := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s %s %.1fms", clientIP(r), r.Method, r.URL.Path, float64(time.Since(start).Microseconds())/1000)
		}
	})
}

func main() {
	cfg := loadConfig()
	db, err := openDB(cfg.DBPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()
	app := newApp(db, cfg)
	app.startPushLoop()
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("BoLog API %s listening on %s (dev=%v smtp=%v site=%q)", serverVersion, cfg.Addr, cfg.Dev, cfg.SMTPHost != "", cfg.SiteDir)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("listen: %v", err)
	}
}
