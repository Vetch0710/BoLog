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
	codeTTL    = 10 * time.Minute
	maxPwdLen  = 128
)

var emailRe = regexp.MustCompile(`^[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}$`)
var usernameRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,20}$`)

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

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

/** 用户名规则：3–20 位字母、数字、下划线，且必须包含字母（避免纯数字与未来手机号登录混淆） */
func usernameProblem(name string) string {
	if name == "" {
		return "请填写用户名"
	}
	if len(name) < 3 || len(name) > 20 {
		return "用户名需为 3–20 位字母、数字或下划线"
	}
	if !usernameRe.MatchString(name) {
		return "用户名只能包含字母、数字和下划线"
	}
	hasLetter := false
	for _, c := range name {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return "用户名需包含至少一个字母，不能全是数字"
	}
	return ""
}

/** 密码规则：至少 8 位，且同时包含字母和数字 */
func passwordProblem(p string) string {
	if len(p) < 8 {
		return "密码至少 8 位"
	}
	if len(p) > maxPwdLen {
		return "密码过长（最多 128 个字符）"
	}
	var hasLetter, hasDigit bool
	for _, r := range p {
		if unicode.IsLetter(r) {
			hasLetter = true
		}
		if unicode.IsDigit(r) {
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return "密码需同时包含字母和数字"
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

// 未找到账号时也跑一次同等成本的密码校验，避免通过响应时间差判断账号是否存在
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

func codeHash(secret, purpose, target, code string) string {
	return hmacHex(secret, "bolog-code|"+purpose+"|"+target+"|"+code)
}

func randomCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func newUUID() string {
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

// ---------- 邮箱验证码 ----------

func (a *App) codeMail(purpose, code string) (subject, text string) {
	switch purpose {
	case "reset":
		return "BoLog 重置密码验证码", "你的 BoLog 重置密码验证码是：" + code + "\n\n10 分钟内有效。如果不是你本人操作，请忽略这封邮件；你的密码不会被修改。\n"
	case "change_email":
		return "BoLog 更换邮箱验证码", "你正在把 BoLog 账号的邮箱更换为当前地址，验证码是：" + code + "\n\n10 分钟内有效。如果不是你本人操作，请忽略这封邮件。\n"
	default:
		return "BoLog 注册验证码", "你的 BoLog 注册验证码是：" + code + "\n\n10 分钟内有效。如果不是你本人操作，请忽略这封邮件。\n"
	}
}

func (a *App) issueCode(target, purpose string) (string, error) {
	code := randomCode()
	now := nowMs()
	h := codeHash(a.cfg.JWTSecret, purpose, target, code)
	if _, err := a.db.Exec("UPDATE verification_codes SET used_at=? WHERE target=? AND purpose=? AND used_at=0", now, target, purpose); err != nil {
		return "", err
	}
	if _, err := a.db.Exec("INSERT INTO verification_codes(id,target,purpose,code_hash,expires_at,used_at,attempts,created_at) VALUES(?,?,?,?,?,0,0,?)",
		newUUID(), target, purpose, h, now+codeTTL.Milliseconds(), now); err != nil {
		return "", err
	}
	a.rememberCode(purpose, target, code)
	subject, text := a.codeMail(purpose, code)
	if err := a.sendMail(target, subject, text); err != nil {
		log.Printf("[mail] send %s to %s failed: %v", purpose, target, err)
		return code, err
	}
	return code, nil
}

/** 校验并消费一次性验证码；返回 ok / none / expired / too_many / wrong */
func (a *App) consumeCode(target, purpose, code string) string {
	now := nowMs()
	var id, hash string
	var expires, attempts int64
	err := a.db.QueryRow("SELECT id,code_hash,expires_at,attempts FROM verification_codes WHERE target=? AND purpose=? AND used_at=0 ORDER BY created_at DESC, rowid DESC LIMIT 1", target, purpose).
		Scan(&id, &hash, &expires, &attempts)
	if err != nil {
		return "none"
	}
	if attempts >= 10 {
		return "too_many"
	}
	if now > expires {
		return "expired"
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(codeHash(a.cfg.JWTSecret, purpose, target, code))) != 1 {
		_, _ = a.db.Exec("UPDATE verification_codes SET attempts=attempts+1 WHERE id=?", id)
		return "wrong"
	}
	_, _ = a.db.Exec("UPDATE verification_codes SET used_at=? WHERE id=?", now, id)
	return "ok"
}

/** 不存在 / 已过期 / 次数过多 / 填错 一律同一提示，避免枚举账号或探测验证码状态 */
func writeCodeErr(w http.ResponseWriter, reason string) {
	_ = reason
	writeErr(w, http.StatusBadRequest, "CODE_INVALID", "验证码不正确或已过期，请重新获取")
}

// ---------- 用户 / 会话 ----------

type userRow struct {
	ID          string
	Username    string
	Email       string
	PassHash    string
	Plan        string
	Status      string
	AvatarFile  string
	AvatarVer   int64
	CreatedAt   int64
	LastLoginAt int64
}

const userSelectCols = "u.id,u.username,u.password_hash,u.plan,u.status,u.avatar_file,u.avatar_ver,u.created_at,u.last_login_at," +
	"COALESCE((SELECT i.value FROM identities i WHERE i.user_id=u.id AND i.kind='email' ORDER BY i.verified_at DESC LIMIT 1),'')"

func scanUserRow(scan func(dest ...any) error) (*userRow, error) {
	u := &userRow{}
	err := scan(&u.ID, &u.Username, &u.PassHash, &u.Plan, &u.Status, &u.AvatarFile, &u.AvatarVer, &u.CreatedAt, &u.LastLoginAt, &u.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (a *App) userByID(uid string) (*userRow, error) {
	row := a.db.QueryRow("SELECT "+userSelectCols+" FROM users u WHERE u.id=?", uid)
	return scanUserRow(row.Scan)
}

func (a *App) userByUsername(name string) (*userRow, error) {
	row := a.db.QueryRow("SELECT "+userSelectCols+" FROM users u WHERE u.username_lower=?", strings.ToLower(strings.TrimSpace(name)))
	return scanUserRow(row.Scan)
}

func (a *App) userByEmail(email string) (*userRow, error) {
	row := a.db.QueryRow("SELECT "+userSelectCols+" FROM users u JOIN identities i ON i.user_id=u.id AND i.kind='email' AND i.verified_at>0 WHERE i.value=?", normalizeEmail(email))
	return scanUserRow(row.Scan)
}

func (a *App) userByPhone(phone string) (*userRow, error) {
	row := a.db.QueryRow("SELECT "+userSelectCols+" FROM users u JOIN identities i ON i.user_id=u.id AND i.kind='phone' AND i.verified_at>0 WHERE i.value=?", phone)
	return scanUserRow(row.Scan)
}

/** 登录标识：含 @ 当邮箱；纯数字先按手机号（预留）；其余按用户名 */
func (a *App) userByIdentifier(identifier string) (*userRow, error) {
	id := strings.TrimSpace(identifier)
	if id == "" {
		return nil, nil
	}
	if strings.Contains(id, "@") {
		return a.userByEmail(id)
	}
	if isAllDigits(id) {
		if u, err := a.userByPhone(id); err != nil || u != nil {
			return u, err
		}
	}
	return a.userByUsername(id)
}

func (a *App) avatarURL(u *userRow) string {
	if u == nil || u.AvatarFile == "" {
		return ""
	}
	return "/avatars/" + u.ID + "?v=" + strconv.FormatInt(u.AvatarVer, 10)
}

func (a *App) profileMap(u *userRow) map[string]any {
	if u == nil {
		return nil
	}
	return map[string]any{
		"id":            u.ID,
		"username":      u.Username,
		"email":         u.Email,
		"emailVerified": u.Email != "",
		"plan":          u.Plan,
		"avatarUrl":     a.avatarURL(u),
		"createdAt":     u.CreatedAt,
	}
}

type authInfo struct {
	UID      string
	DeviceID string
	Username string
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
	var username, status string
	var revoked int64
	err := a.db.QueryRow("SELECT u.username,u.status,d.revoked_at FROM devices d JOIN users u ON u.id=d.user_id WHERE d.id=? AND u.id=?", dev, uid).Scan(&username, &status, &revoked)
	if err != nil || revoked != 0 || status != "active" {
		return authInfo{}, errors.New("session invalid")
	}
	return authInfo{UID: uid, DeviceID: dev, Username: username}, nil
}

func (a *App) requireAuth(w http.ResponseWriter, r *http.Request) (authInfo, bool) {
	info, err := a.authenticate(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "登录已失效，请重新登录")
		return authInfo{}, false
	}
	return info, true
}

func trimRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func (a *App) newSession(uid, deviceName string) (map[string]any, error) {
	u, err := a.userByID(uid)
	if err != nil || u == nil {
		return nil, errors.New("user not found")
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = "Windows 设备"
	}
	deviceName = trimRunes(deviceName, 40)
	devID := newUUID()
	refresh := randomHex(32)
	now := nowMs()
	_, err = a.db.Exec("INSERT INTO devices(id,user_id,name,refresh_token_hash,created_at,last_seen_at,revoked_at) VALUES(?,?,?,?,?,?,0)",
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
		"user":       a.profileMap(u),
		"serverTime": now,
	}, nil
}

func (a *App) withDevCode(res map[string]any, purpose, target, code string) map[string]any {
	if a.cfg.Dev {
		res["devCode"] = code
	}
	return res
}

// ---------- 请求体 ----------

type registerCodeReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
}

type registerReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
	Code     string `json:"code"`
	Agree    bool   `json:"agree"`
	Device   string `json:"device"`
}

type loginReq struct {
	Identifier string `json:"identifier"`
	Email      string `json:"email"` // 兼容旧字段名
	Password   string `json:"password"`
	Device     string `json:"device"`
}

type tokenReq struct {
	Refresh string `json:"refreshToken"`
}

type emailReq struct {
	Email string `json:"email"`
}

type resetReq struct {
	Email       string `json:"email"`
	Code        string `json:"code"`
	NewPassword string `json:"newPassword"`
}

// ---------- handlers：注册 / 验证码 ----------

/** 注册第一步：校验用户名 / 密码 / 邮箱，向邮箱发送 6 位验证码 */
func (a *App) hRegisterCode(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("regcode:"+ip, 30, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req registerCodeReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	username := strings.TrimSpace(req.Username)
	email := normalizeEmail(req.Email)
	if msg := usernameProblem(username); msg != "" {
		writeErr(w, http.StatusBadRequest, "USERNAME_INVALID", msg)
		return
	}
	if msg := passwordProblem(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", msg)
		return
	}
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if taken, err := a.userByUsername(username); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	} else if taken != nil {
		writeErr(w, http.StatusConflict, "USERNAME_TAKEN", "该用户名已被使用，换一个试试")
		return
	}
	if taken, err := a.userByEmail(email); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	} else if taken != nil {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已注册，请直接登录或找回密码")
		return
	}
	if !a.allow("codesend:register:"+email, 1, 60*time.Second) {
		writeErr(w, http.StatusTooManyRequests, "CODE_COOLDOWN", "验证码已发送，请 60 秒后再试")
		return
	}
	if !a.allow("regmail:"+email, 8, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "该邮箱发送太频繁，请稍后再试")
		return
	}
	code, err := a.issueCode(email, "register")
	if err != nil {
		writeErr(w, http.StatusBadGateway, "MAIL_FAILED", "验证邮件发送失败，请稍后重试")
		return
	}
	writeJSON(w, http.StatusOK, a.withDevCode(map[string]any{"ok": true, "message": "验证码已发送，请查收邮箱", "cooldown": 60}, "register", email, code))
}

/** 注册第二步：校验邮箱验证码，创建账号并直接登录 */
func (a *App) hRegister(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("register:"+ip, 20, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req registerReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	username := strings.TrimSpace(req.Username)
	email := normalizeEmail(req.Email)
	code := strings.TrimSpace(req.Code)
	if msg := usernameProblem(username); msg != "" {
		writeErr(w, http.StatusBadRequest, "USERNAME_INVALID", msg)
		return
	}
	if msg := passwordProblem(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", msg)
		return
	}
	if !validEmail(email) {
		writeErr(w, http.StatusBadRequest, "INVALID_EMAIL", "邮箱格式不正确")
		return
	}
	if !req.Agree {
		writeErr(w, http.StatusBadRequest, "AGREE_REQUIRED", "请先阅读并同意《用户协议》和《隐私政策》")
		return
	}
	if !isSixDigits(code) {
		writeErr(w, http.StatusBadRequest, "CODE_INVALID", "请输入 6 位数字验证码")
		return
	}
	if taken, err := a.userByUsername(username); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	} else if taken != nil {
		writeErr(w, http.StatusConflict, "USERNAME_TAKEN", "该用户名已被使用，换一个试试")
		return
	}
	if taken, err := a.userByEmail(email); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	} else if taken != nil {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已注册，请直接登录或找回密码")
		return
	}
	if reason := a.consumeCode(email, "register", code); reason != "ok" {
		writeCodeErr(w, reason)
		return
	}
	ph, err := hashPassword(req.Password)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVER_ERROR", "注册失败，请稍后再试")
		return
	}
	now := nowMs()
	uid := newUUID()
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注册失败，请稍后再试")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("INSERT INTO users(id,username,username_lower,password_hash,plan,status,created_at,last_login_at) VALUES(?,?,?,?,'free','active',?,?)",
		uid, username, strings.ToLower(username), ph, now, now); err != nil {
		if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			writeErr(w, http.StatusConflict, "USERNAME_TAKEN", "该用户名已被使用，换一个试试")
			return
		}
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注册失败，请稍后再试")
		return
	}
	if _, err := tx.Exec("INSERT INTO identities(id,user_id,kind,value,verified_at,created_at) VALUES(?,?,'email',?,?,?)",
		newUUID(), uid, email, now, now); err != nil {
		if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已注册，请直接登录或找回密码")
			return
		}
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注册失败，请稍后再试")
		return
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注册失败，请稍后再试")
		return
	}
	sess, err := a.newSession(uid, req.Device)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "创建会话失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

// ---------- handlers：登录 / 刷新 / 退出 / 找回 ----------

const (
	loginIDMaxFails = 5
	loginIPMaxFails = 20
	loginFailWindow = 15 * time.Minute
)

/** 同一账号标识连续失败 5 次或同一 IP 失败 20 次，15 分钟内拒绝继续尝试（成功登录只清该标识计数） */
func (a *App) loginLocked(key, ip string) bool {
	now := time.Now().Unix()
	cutoff := now - int64(loginFailWindow.Seconds())
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.loginFails == nil {
		return false
	}
	check := func(k string, limit int) bool {
		arr := a.loginFails[k]
		kept := arr[:0]
		for _, t := range arr {
			if t > cutoff {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(a.loginFails, k)
		} else {
			a.loginFails[k] = kept
		}
		return len(kept) >= limit
	}
	return check("id:"+key, loginIDMaxFails) || check("i:"+ip, loginIPMaxFails)
}

func (a *App) noteLoginFail(key, ip string) {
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
	a.loginFails["id:"+key] = append(a.loginFails["id:"+key], now)
	a.loginFails["i:"+ip] = append(a.loginFails["i:"+ip], now)
}

func (a *App) clearLoginFail(key string) {
	a.loginMu.Lock()
	delete(a.loginFails, "id:"+key)
	a.loginMu.Unlock()
}

func loginKey(identifier string) string {
	id := strings.TrimSpace(identifier)
	if strings.Contains(id, "@") {
		return normalizeEmail(id)
	}
	return strings.ToLower(id)
}

/** 登录：账号标识可以是用户名或已验证邮箱（+ 密码）；手机号登录接口已预留 */
func (a *App) hLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("login:"+ip, 80, 15*time.Minute) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "尝试太频繁，请 15 分钟后再试")
		return
	}
	var req loginReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	identifier := strings.TrimSpace(req.Identifier)
	if identifier == "" {
		identifier = strings.TrimSpace(req.Email)
	}
	if identifier == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请输入账号和密码")
		return
	}
	key := loginKey(identifier)
	if !a.allow("login-id:"+key, 25, 15*time.Minute) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "尝试太频繁，请 15 分钟后再试")
		return
	}
	if a.loginLocked(key, ip) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "尝试次数过多，请 15 分钟后再试")
		return
	}
	u, err := a.userByIdentifier(identifier)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	okPw := false
	if u != nil && u.Status == "active" {
		okPw = verifyPassword(req.Password, u.PassHash)
	} else {
		// 未注册 / 不可用：也跑一次同等成本的校验，响应时间与密码错误一致
		_ = verifyPassword(req.Password, dummyPwdHash)
	}
	if !okPw {
		a.noteLoginFail(key, ip)
		writeErr(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "账号或密码不正确")
		return
	}
	a.clearLoginFail(key)
	now := nowMs()
	_, _ = a.db.Exec("UPDATE users SET last_login_at=? WHERE id=?", now, u.ID)
	sess, err := a.newSession(u.ID, req.Device)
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
	var req tokenReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil || strings.TrimSpace(req.Refresh) == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	var devID, uid, status string
	var revoked, lastSeen int64
	err := a.db.QueryRow(`SELECT d.id,d.user_id,d.revoked_at,d.last_seen_at,u.status FROM devices d JOIN users u ON u.id=d.user_id WHERE d.refresh_token_hash=?`, sha256Hex(req.Refresh)).
		Scan(&devID, &uid, &revoked, &lastSeen, &status)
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
	u, err := a.userByID(uid)
	if err != nil || u == nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "刷新登录失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "access": a.makeAccess(uid, devID), "refresh": newRefresh, "expiresIn": int(accessTTL.Seconds()),
		"deviceId": devID, "user": a.profileMap(u),
	})
}

func (a *App) hLogout(w http.ResponseWriter, r *http.Request) {
	var req tokenReq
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
	var req emailReq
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
	// 只有已激活账号真正发信；未注册 / 不可用也返回同样的成功文案，避免枚举邮箱
	if u == nil || u.Status != "active" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	if !a.allow("codesend:reset:"+email, 1, 60*time.Second) {
		writeErr(w, http.StatusTooManyRequests, "CODE_COOLDOWN", "验证码已发送，请 60 秒后再试")
		return
	}
	code, err := a.issueCode(email, "reset")
	if err != nil {
		log.Printf("[mail] forgot send to %s failed: %v", email, err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	writeJSON(w, http.StatusOK, a.withDevCode(map[string]any{"ok": true, "message": msg}, "reset", email, code))
}

func (a *App) hReset(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.allow("reset:"+ip, 30, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作太频繁，请稍后再试")
		return
	}
	var req resetReq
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
		writeCodeErr(w, "none")
		return
	}
	if reason := a.consumeCode(email, "reset", code); reason != "ok" {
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

func (a *App) hDevLastCode(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.Dev {
		http.NotFound(w, r)
		return
	}
	target := normalizeEmail(r.URL.Query().Get("email"))
	if target == "" {
		target = strings.TrimSpace(r.URL.Query().Get("target"))
	}
	purpose := r.URL.Query().Get("kind")
	if purpose == "" || purpose == "verify" {
		purpose = "register"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "code": a.lastCode(purpose, target)})
}
