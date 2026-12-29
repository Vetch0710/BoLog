package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/argon2"
)

const (
	accessTTL  = 2 * time.Hour
	refreshTTL = 30 * 24 * time.Hour
	codeTTL    = 15 * time.Minute
	maxPwdLen  = 128
)

var emailRe = regexp.MustCompile(`^[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}$`)

func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func validEmail(e string) bool { return len(e) <= 254 && emailRe.MatchString(e) }

func isSixDigits(s string) bool {
	if len(s) != 6 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func passwordProblem(p string) string {
	if len(p) < 8 {
		return "密码至少 8 位"
	}
	if len(p) > maxPwdLen {
		return "密码过长（最多 128 个字符）"
	}
	var upper, lower bool
	for _, r := range p {
		if unicode.IsUpper(r) {
			upper = true
		}
		if unicode.IsLower(r) {
			lower = true
		}
	}
	if !upper {
		return "密码需包含至少一个大写字母"
	}
	if !lower {
		return "密码需包含至少一个小写字母"
	}
	return ""
}

// ---------- 密码（argon2id） ----------

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, 1, 32*1024, 2, 32)
	return fmt.Sprintf("argon2id$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(pw, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 3 || parts[0] != "argon2id" {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[1])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, 1, 32*1024, 2, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// 未注册邮箱登录时用它跑一次同等成本的密码校验，避免通过响应时间差判断邮箱是否存在
var dummyPwdHash string

func init() {
	dummyPwdHash, _ = hashPassword("bolog-dummy-password-for-timing-only")
}

// ---------- 令牌 ----------

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func hmacHex(secret, msg string) string {
	m := hmac.New(sha256.New, []byte(secret))
	_, _ = m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

func codeHash(secret, kind, email, code string) string {
	return hmacHex(secret, "bolog-"+kind+"|"+email+"|"+code)
}

func randomCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func newUUID() string {
	// 复用 storage.go 的 uuidV4；单独命名以免与任何外部依赖冲突
	return uuidV4()
}

/** access token：base64url(payload).hmac  payload = uid|deviceId|unixExp */
func (a *App) makeAccess(uid, deviceID string) string {
	exp := time.Now().Add(accessTTL).Unix()
	payload := fmt.Sprintf("%s|%s|%d", uid, deviceID, exp)
	p64 := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return p64 + "." + hmacHex(a.cfg.JWTSecret, "access|"+p64)
}

func (a *App) parseAccess(tok string) (uid, deviceID string, ok bool) {
	i := strings.LastIndexByte(tok, '.')
	if i <= 0 {
		return "", "", false
	}
	p64, sig := tok[:i], tok[i+1:]
	if !hmac.Equal([]byte(sig), []byte(hmacHex(a.cfg.JWTSecret, "access|"+p64))) {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 {
		return "", "", false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() >= exp {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// ---------- 邮件发送 ----------

func (a *App) sendMail(to, subject, text string) error {
	c := a.cfg
	if c.SMTPHost == "" {
		if !c.Dev {
			return fmt.Errorf("SMTP 未配置（请在 /etc/bolog/env 配置发信服务）")
		}
		log.Printf("[mail:dev] to=%s subject=%s code-body=%q", to, subject, strings.Split(text, "\n")[0])
		return nil
	}
	from := c.SMTPFrom
	if from == "" {
		from = c.SMTPUser
	}
	host := c.SMTPHost
	addr := net.JoinHostPort(host, strconv.Itoa(c.SMTPPort))

	var conn net.Conn
	var err error
	if c.SMTPSSL {
		conn, err = tls.Dial("tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = net.DialTimeout("tcp", addr, 12*time.Second)
	}
	if err != nil {
		return fmt.Errorf("连接发信服务器失败：%w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("建立 SMTP 会话失败：%w", err)
	}
	defer client.Close()
	if !c.SMTPSSL {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("STARTTLS 失败：%w", err)
			}
		}
	}
	if c.SMTPUser != "" {
		auth := smtp.PlainAuth("", c.SMTPUser, c.SMTPPass, host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败：%w", err)
		}
	}
	if err := client.Mail(c.SMTPUser); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(buildMail(from, to, subject, text)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return client.Quit()
}

/** 生成全局唯一的 Message-ID（事务邮件缺少它会被部分收件方判为可疑） */
func mailMessageID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("<%d@bobobo.cyou>", time.Now().UnixNano())
	}
	return "<" + hex.EncodeToString(buf) + "@bobobo.cyou>"
}

func buildMail(from, to, subject, text string) []byte {
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Reply-To: " + from + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: " + mailMessageID() + "\r\n")
	b.WriteString("Auto-Submitted: auto-generated\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	enc := base64.StdEncoding.EncodeToString([]byte(text))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return []byte(b.String())
}

func (a *App) issueCode(uid, email, kind string, ip string) (string, error) {
	code := randomCode()
	now := nowMs()
	h := codeHash(a.cfg.JWTSecret, kind, email, code)
	_, err := a.db.Exec("UPDATE email_tokens SET used_at=? WHERE user_id=? AND kind=? AND used_at=0", now, uid, kind)
	if err != nil {
		return "", err
	}
	_, err = a.db.Exec("INSERT INTO email_tokens(id,user_id,kind,token_hash,expires_at,used_at,attempts) VALUES(?,?,?,?,?,0,0)",
		newUUID(), uid, kind, h, now+codeTTL.Milliseconds())
	if err != nil {
		return "", err
	}
	var subject, text string
	if kind == "verify" {
		subject = "BoLog 邮箱验证码"
		text = "你的 BoLog 邮箱验证码是：" + code + "\n\n15 分钟内有效。如果不是你本人操作，请忽略这封邮件。\n"
	} else {
		subject = "BoLog 重置密码验证码"
		text = "你的 BoLog 重置密码验证码是：" + code + "\n\n15 分钟内有效。如果不是你本人操作，请忽略这封邮件；你的密码不会被修改。\n"
	}
	a.rememberCode(kind, email, code)
	if err := a.sendMail(email, subject, text); err != nil {
		log.Printf("[mail] send to %s failed: %v", email, err)
		return code, err
	}
	return code, nil
}

/** 校验并消费一次性验证码（verify / reset）；返回 ok / none / expired / too_many / wrong */
func (a *App) consumeCode(userID, email, kind, code string) string {
	now := nowMs()
	var id, hash string
	var expires int64
	var attempts int
	err := a.db.QueryRow("SELECT id,token_hash,expires_at,attempts FROM email_tokens WHERE user_id=? AND kind=? AND used_at=0 ORDER BY expires_at DESC LIMIT 1", userID, kind).Scan(&id, &hash, &expires, &attempts)
	if err != nil {
		return "none"
	}
	if attempts >= 10 {
		return "too_many"
	}
	if now > expires {
		return "expired"
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(codeHash(a.cfg.JWTSecret, kind, email, code))) != 1 {
		_, _ = a.db.Exec("UPDATE email_tokens SET attempts=attempts+1 WHERE id=?", id)
		return "wrong"
	}
	_, _ = a.db.Exec("UPDATE email_tokens SET used_at=? WHERE id=?", now, id)
	return "ok"
}

/** 把验证码校验结果写成对应的错误响应 */
func writeCodeErr(w http.ResponseWriter, reason string) {
	// 不存在 / 已过期 / 次数过多 / 填错 一律同一提示，避免枚举邮箱或探测验证码状态
	_ = reason
	writeErr(w, http.StatusBadRequest, "CODE_INVALID", "验证码不正确或已过期，请重新获取")
}

// ---------- 注册工单（邮箱验证通过后、设置密码前的一次性凭据） ----------

const regTicketTTL = 15 * time.Minute

func (a *App) issueRegTicket(uid, email string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(uid + "|" + email + "|" + strconv.FormatInt(time.Now().Add(regTicketTTL).Unix(), 10)))
	return payload + "." + hmacHex(a.cfg.JWTSecret, "reg-ticket|"+payload)
}

func (a *App) parseRegTicket(ticket string) (uid, email string, ok bool) {
	parts := strings.Split(strings.TrimSpace(ticket), ".")
	if len(parts) != 2 {
		return "", "", false
	}
	want := hmacHex(a.cfg.JWTSecret, "reg-ticket|"+parts[0])
	if subtle.ConstantTimeCompare([]byte(want), []byte(parts[1])) != 1 {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", false
	}
	bits := strings.Split(string(raw), "|")
	if len(bits) != 3 {
		return "", "", false
	}
	exp, err := strconv.ParseInt(bits[2], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return "", "", false
	}
	return bits[0], bits[1], true
}

// ---------- 用户 / 会话 ----------

type userRow struct {
	ID       string
	Email    string
	PassHash string
	Status   string
}

func (a *App) userByEmail(email string) (*userRow, error) {
	u := &userRow{}
	err := a.db.QueryRow("SELECT id,email,password_hash,status FROM users WHERE email=?", email).Scan(&u.ID, &u.Email, &u.PassHash, &u.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (a *App) newSession(uid, email, deviceName string) (map[string]any, error) {
	if strings.TrimSpace(deviceName) == "" {
		deviceName = "Windows 设备"
	}
	deviceName = trimRunes(deviceName, 40)
	devID := newUUID()
	refresh := randomHex(32)
	now := nowMs()
	_, err := a.db.Exec("INSERT INTO devices(id,user_id,name,refresh_token_hash,created_at,last_seen_at,revoked_at) VALUES(?,?,?,?,?,?,0)",
		devID, uid, deviceName, sha256Hex(refresh), now, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":         true,
		"access":     a.makeAccess(uid, devID),
		"refresh":    refresh,
		"expiresIn":  int(accessTTL.Seconds()),
		"deviceId":   devID,
		"user":       map[string]any{"id": uid, "email": email},
		"serverTime": now,
	}, nil
}

func trimRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

type authInfo struct {
	UID      string
	DeviceID string
	Email    string
}

func (a *App) authenticate(r *http.Request) (authInfo, error) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return authInfo{}, errors.New("no token")
	}
	uid, dev, ok := a.parseAccess(strings.TrimSpace(h[7:]))
	if !ok {
		return authInfo{}, errors.New("bad token")
	}
	var email, status string
	var revoked int64
	err := a.db.QueryRow("SELECT u.email,u.status,d.revoked_at FROM devices d JOIN users u ON u.id=d.user_id WHERE d.id=? AND u.id=?", dev, uid).Scan(&email, &status, &revoked)
	if err != nil || revoked != 0 || status != "active" {
		return authInfo{}, errors.New("session invalid")
	}
	return authInfo{UID: uid, DeviceID: dev, Email: email}, nil
}

func (a *App) requireAuth(w http.ResponseWriter, r *http.Request) (authInfo, bool) {
	info, err := a.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "登录已失效，请重新登录")
		return authInfo{}, false
	}
	return info, true
}

// ---------- 请求体 ----------

type authReq struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	NewPassword string `json:"newPassword"`
	Code        string `json:"code"`
	Agree       bool   `json:"agree"`
	Invite      string `json:"invite"`
	Device      string `json:"device"`
	Refresh     string `json:"refreshToken"`
	Ticket      string `json:"ticket"`
}

func (a *App) withDevCode(res map[string]any, kind, email, code string, ip string) map[string]any {
	if a.cfg.Dev {
		res["devCode"] = code
	}
	return res
}

// ---------- handlers：认证 ----------

/** 注册第一步：提交邮箱，发送 6 位验证码（未设置密码；已存在的 pending 账号允许重发） */
func (a *App) hRegister(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("reg:"+ip, 20, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	email := normalizeEmail(req.Email)
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !req.Agree {
		writeErr(w, http.StatusBadRequest, "AGREE_REQUIRED", "请先阅读并同意《用户协议》和《隐私政策》")
		return
	}
	if a.cfg.InviteCode != "" && strings.TrimSpace(req.Invite) != a.cfg.InviteCode {
		writeErr(w, http.StatusForbidden, "INVITE_REQUIRED", "注册需要邀请码")
		return
	}
	if !a.allow("regmail:"+email, 6, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "该邮箱发送太频繁，请稍后再试")
		return
	}
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	now := time.Now().UnixMilli()
	resending := false
	if u == nil {
		uid := newUUID()
		if _, err := a.db.Exec("INSERT INTO users(id,email,password_hash,status,created_at,last_login_at) VALUES(?,?,'','pending',?,0)", uid, email, now); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注册失败，请稍后再试")
			return
		}
		u = &userRow{ID: uid, Email: email, Status: "pending"}
	} else if u.Status == "pending" {
		resending = true
	} else if u.Status == "active" {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已注册，请直接登录或找回密码")
		return
	} else {
		writeErr(w, http.StatusForbidden, "ACCOUNT_DISABLED", "账号不可用，请联系管理员")
		return
	}
	code, err := a.issueCode(u.ID, email, "verify", ip)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "MAIL_FAILED", "验证邮件发送失败，请稍后重试")
		return
	}
	msg := "验证码已发送，请查收邮箱"
	if resending {
		msg = "验证码已重新发送，请查收邮箱"
	}
	writeJSON(w, http.StatusOK, a.withDevCode(map[string]any{"ok": true, "message": msg}, "verify", email, code, ip))
}

/** 重新发送验证码（仅待验证账号；已激活返回 ALREADY_VERIFIED） */
func (a *App) hResend(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("resend:"+ip, 20, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	email := normalizeEmail(req.Email)
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !a.allow("regmail:"+email, 6, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "该邮箱发送太频繁，请稍后再试")
		return
	}
	msg := "验证码已重新发送，请查收邮箱"
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	// 只有待验证账号真正发信；未注册 / 已验证 / 不可用也返回同样文案，避免被用来枚举邮箱
	if u == nil || u.Status != "pending" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	code, err := a.issueCode(u.ID, email, "verify", ip)
	if err != nil {
		log.Printf("[mail] resend to %s failed: %v", email, err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	writeJSON(w, http.StatusOK, a.withDevCode(map[string]any{"ok": true, "message": msg}, "verify", email, code, ip))
}

/** 注册第二步：校验邮箱验证码，通过后签发设置密码用的工单 */
func (a *App) hVerifyCode(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("verify:"+ip, 60, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	email := normalizeEmail(req.Email)
	code := strings.TrimSpace(req.Code)
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !isSixDigits(code) {
		writeErr(w, http.StatusBadRequest, "CODE_INVALID", "请输入 6 位数字验证码")
		return
	}
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	// 未注册 / 已验证 / 不可用 / 验证码不对，统一返回同一错误，避免枚举邮箱或探测验证码状态
	if u == nil || u.Status != "pending" {
		writeCodeErr(w, "")
		return
	}
	if reason := a.consumeCode(u.ID, email, "verify", code); reason != "ok" {
		writeCodeErr(w, reason)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ticket": a.issueRegTicket(u.ID, email)})
}

/** 注册第三步：用工单设置密码，激活账号并直接登录 */
func (a *App) hCompleteRegister(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("complete:"+ip, 30, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	uid, email, ok := a.parseRegTicket(req.Ticket)
	if !ok {
		writeErr(w, http.StatusBadRequest, "TICKET_INVALID", "邮箱验证已过期，请重新获取验证码")
		return
	}
	if msg := passwordProblem(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", msg)
		return
	}
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	if u == nil || u.ID != uid {
		writeErr(w, http.StatusBadRequest, "TICKET_INVALID", "邮箱验证已过期，请重新获取验证码")
		return
	}
	if u.Status == "active" {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已注册，请直接登录")
		return
	}
	if u.Status != "pending" {
		writeErr(w, http.StatusForbidden, "ACCOUNT_DISABLED", "账号不可用，请联系管理员")
		return
	}
	ph, err := hashPassword(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVER_ERROR", "注册失败，请稍后再试")
		return
	}
	now := time.Now().UnixMilli()
	res, err := a.db.Exec("UPDATE users SET password_hash=?, status='active', last_login_at=? WHERE id=? AND status='pending'", ph, now, u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注册失败，请稍后再试")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已注册，请直接登录")
		return
	}
	sess, err := a.newSession(u.ID, email, req.Device)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "创建会话失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

const (
	loginEmailMaxFails = 5
	loginIPMaxFails    = 20
	loginFailWindow    = 15 * time.Minute
)

/** 同一邮箱连续失败 5 次或同一 IP 失败 20 次，15 分钟内拒绝继续尝试（成功登录只清邮箱计数） */
func (a *App) loginLocked(email, ip string) bool {
	now := time.Now().Unix()
	cutoff := now - int64(loginFailWindow.Seconds())
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.loginFails == nil {
		return false
	}
	check := func(key string, limit int) bool {
		arr := a.loginFails[key]
		kept := arr[:0]
		for _, t := range arr {
			if t > cutoff {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(a.loginFails, key)
		} else {
			a.loginFails[key] = kept
		}
		return len(kept) >= limit
	}
	return check("e:"+email, loginEmailMaxFails) || check("i:"+ip, loginIPMaxFails)
}

func (a *App) noteLoginFail(email, ip string) {
	now := time.Now().Unix()
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.loginFails == nil {
		a.loginFails = map[string][]int64{}
	}
	if len(a.loginFails) > 20000 {
		cutoff := now - int64(loginFailWindow.Seconds())
		for k, arr := range a.loginFails {
			if len(arr) == 0 || arr[len(arr)-1] <= cutoff {
				delete(a.loginFails, k)
			}
		}
	}
	a.loginFails["e:"+email] = append(a.loginFails["e:"+email], now)
	a.loginFails["i:"+ip] = append(a.loginFails["i:"+ip], now)
}

func (a *App) clearLoginFail(email string) {
	a.loginMu.Lock()
	delete(a.loginFails, "e:"+email)
	a.loginMu.Unlock()
}

func (a *App) hLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("login:"+ip, 80, 15*time.Minute) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "尝试太频繁，请 15 分钟后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	email := normalizeEmail(req.Email)
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !a.allow("login-mail:"+email, 25, 15*time.Minute) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "尝试太频繁，请 15 分钟后再试")
		return
	}
	if a.loginLocked(email, ip) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "尝试次数过多，请 15 分钟后再试")
		return
	}
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	okPw := false
	if u != nil && u.Status == "active" {
		okPw = verifyPassword(req.Password, u.PassHash)
	} else {
		// 未注册 / 未完成注册 / 不可用：也跑一次同等成本的校验，响应时间与密码错误一致
		_ = verifyPassword(req.Password, dummyPwdHash)
	}
	if !okPw {
		a.noteLoginFail(email, ip)
		// 统一提示，不区分“邮箱未注册 / 未完成注册 / 密码错误 / 账号不可用”，避免邮箱枚举
		writeErr(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "邮箱或密码不正确")
		return
	}
	a.clearLoginFail(email)
	now := time.Now().UnixMilli()
	_, _ = a.db.Exec("UPDATE users SET last_login_at=? WHERE id=?", now, u.ID)
	sess, err := a.newSession(u.ID, email, req.Device)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "创建会话失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (a *App) hRefresh(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("refresh:"+ip, 180, 15*time.Minute) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil || strings.TrimSpace(req.Refresh) == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	var devID, uid, email, status string
	var revoked, lastSeen int64
	err := a.db.QueryRow(`SELECT d.id,d.user_id,d.revoked_at,d.last_seen_at,u.email,u.status FROM devices d JOIN users u ON u.id=d.user_id WHERE d.refresh_token_hash=?`, sha256Hex(req.Refresh)).
		Scan(&devID, &uid, &revoked, &lastSeen, &email, &status)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusUnauthorized, "REFRESH_INVALID", "登录已失效，请重新登录")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	if revoked != 0 || status != "active" || nowMs()-lastSeen > refreshTTL.Milliseconds() {
		writeErr(w, http.StatusUnauthorized, "REFRESH_INVALID", "登录已过期，请重新登录")
		return
	}
	newRefresh := randomHex(32)
	if _, err := a.db.Exec("UPDATE devices SET refresh_token_hash=?, last_seen_at=? WHERE id=?", sha256Hex(newRefresh), nowMs(), devID); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "刷新登录失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "access": a.makeAccess(uid, devID), "refresh": newRefresh, "expiresIn": int(accessTTL.Seconds()),
		"deviceId": devID, "user": map[string]any{"id": uid, "email": email},
	})
}

func (a *App) hLogout(w http.ResponseWriter, r *http.Request) {
	var req authReq
	_ = decodeJSON(w, r, 16<<10, &req)
	now := nowMs()
	if strings.TrimSpace(req.Refresh) != "" {
		_, _ = a.db.Exec("UPDATE devices SET revoked_at=? WHERE refresh_token_hash=? AND revoked_at=0", now, sha256Hex(req.Refresh))
	} else if info, err := a.authenticate(r); err == nil {
		_, _ = a.db.Exec("UPDATE devices SET revoked_at=? WHERE id=? AND user_id=?", now, info.DeviceID, info.UID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) hForgot(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("forgot:"+ip, 10, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	email := normalizeEmail(req.Email)
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !a.allow("forgot-mail:"+email, 5, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "发送太频繁，请稍后再试")
		return
	}
	msg := "如果该邮箱已注册，重置验证码已发送，请查收邮箱"
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	// 只有已激活账号真正发信；未注册 / 未完成注册 / 不可用也返回同样的成功文案，避免枚举邮箱
	if u == nil || u.Status != "active" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	code, err := a.issueCode(u.ID, email, "reset", ip)
	if err != nil {
		log.Printf("[mail] forgot send to %s failed: %v", email, err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	writeJSON(w, http.StatusOK, a.withDevCode(map[string]any{"ok": true, "message": msg}, "reset", email, code, ip))
}

func (a *App) hReset(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("reset:"+ip, 30, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	email := normalizeEmail(req.Email)
	code := strings.TrimSpace(req.Code)
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !isSixDigits(code) {
		writeErr(w, http.StatusBadRequest, "CODE_INVALID", "请输入 6 位数字验证码")
		return
	}
	if msg := passwordProblem(req.NewPassword); msg != "" {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", msg)
		return
	}
	u, err := a.userByEmail(email)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	if u == nil || u.Status != "active" {
		// 与验证码错误同一提示，避免枚举邮箱
		writeCodeErr(w, "")
		return
	}
	if reason := a.consumeCode(u.ID, email, "reset", code); reason != "ok" {
		writeCodeErr(w, reason)
		return
	}
	ph, err := hashPassword(req.NewPassword)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVER_ERROR", "重置密码失败，请稍后再试")
		return
	}
	now := nowMs()
	_, _ = a.db.Exec("UPDATE users SET password_hash=? WHERE id=?", ph, u.ID)
	// 重置密码后吊销所有设备，要求重新登录
	_, _ = a.db.Exec("UPDATE devices SET revoked_at=? WHERE user_id=? AND revoked_at=0", now, u.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "密码已重置，请使用新密码登录"})
}

func (a *App) hMe(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": map[string]any{"id": info.UID, "email": info.Email}, "deviceId": info.DeviceID})
}

func (a *App) hDeleteAccount(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req authReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	u, err := a.userByEmail(info.Email)
	if err != nil || u == nil || !verifyPassword(req.Password, u.PassHash) {
		writeErr(w, http.StatusForbidden, "INVALID_CREDENTIALS", "密码不正确")
		return
	}
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注销失败，请稍后再试")
		return
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		"DELETE FROM sync_history WHERE user_id=?",
		"DELETE FROM sync_docs WHERE user_id=?",
		"DELETE FROM devices WHERE user_id=?",
		"DELETE FROM email_tokens WHERE user_id=?",
		"DELETE FROM users WHERE id=?",
	} {
		if _, err := tx.Exec(q, info.UID); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注销失败，请稍后再试")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注销失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) hDevLastCode(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.Dev {
		http.NotFound(w, r)
		return
	}
	email := normalizeEmail(r.URL.Query().Get("email"))
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "verify"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "code": a.lastCode(kind, email)})
}
