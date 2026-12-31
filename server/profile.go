package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxAvatarBytes = 512 << 10

func (a *App) avatarDir() string {
	if a.cfg.AvatarDir != "" {
		return a.cfg.AvatarDir
	}
	if a.cfg.DBPath != "" && a.cfg.DBPath != ":memory:" {
		return filepath.Join(filepath.Dir(a.cfg.DBPath), "avatars")
	}
	return filepath.Join(os.TempDir(), "bolog-avatars")
}

func (a *App) removeAvatarFiles(uid string) {
	for _, ext := range []string{".png", ".jpg"} {
		_ = os.Remove(filepath.Join(a.avatarDir(), uid+ext))
	}
}

func (a *App) freshProfile(w http.ResponseWriter, uid string, extra map[string]any) {
	u, err := a.userByID(uid)
	if err != nil || u == nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取账号信息失败")
		return
	}
	out := map[string]any{"ok": true, "user": a.profileMap(u)}
	for k, v := range extra {
		out[k] = v
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *App) hMe(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	a.freshProfile(w, info.UID, map[string]any{"deviceId": info.DeviceID})
}

type updateUsernameReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *App) hUpdateUsername(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req updateUsernameReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	username := strings.TrimSpace(req.Username)
	if msg := usernameProblem(username); msg != "" {
		writeErr(w, http.StatusBadRequest, "USERNAME_INVALID", msg)
		return
	}
	u, err := a.userByID(info.UID)
	if err != nil || u == nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取账号信息失败")
		return
	}
	if !verifyPassword(req.Password, u.PassHash) {
		writeErr(w, http.StatusForbidden, "INVALID_CREDENTIALS", "密码不正确")
		return
	}
	lower := strings.ToLower(username)
	var other string
	err = a.db.QueryRow("SELECT id FROM users WHERE username_lower=? AND id<>?", lower, info.UID).Scan(&other)
	if err == nil {
		writeErr(w, http.StatusConflict, "USERNAME_TAKEN", "该用户名已被使用")
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	if _, err := a.db.Exec("UPDATE users SET username=?, username_lower=? WHERE id=?", username, lower, info.UID); err != nil {
		if strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			writeErr(w, http.StatusConflict, "USERNAME_TAKEN", "该用户名已被使用")
			return
		}
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存失败，请稍后再试")
		return
	}
	a.freshProfile(w, info.UID, nil)
}

type changePasswordReq struct {
	OldPassword string `json:"oldPassword"`
	NewPassword string `json:"newPassword"`
}

func (a *App) hChangePassword(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req changePasswordReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	u, err := a.userByID(info.UID)
	if err != nil || u == nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取账号信息失败")
		return
	}
	if !verifyPassword(req.OldPassword, u.PassHash) {
		writeErr(w, http.StatusForbidden, "INVALID_CREDENTIALS", "当前密码不正确")
		return
	}
	if msg := passwordProblem(req.NewPassword); msg != "" {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", msg)
		return
	}
	if verifyPassword(req.NewPassword, u.PassHash) {
		writeErr(w, http.StatusBadRequest, "SAME_PASSWORD", "新密码不能与当前密码相同")
		return
	}
	ph, err := hashPassword(req.NewPassword)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVER_ERROR", "保存失败，请稍后再试")
		return
	}
	now := nowMs()
	if _, err := a.db.Exec("UPDATE users SET password_hash=? WHERE id=?", ph, u.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存失败，请稍后再试")
		return
	}
	// 其它设备全部下线，当前设备保持登录
	_, _ = a.db.Exec("UPDATE devices SET revoked_at=? WHERE user_id=? AND id<>? AND revoked_at=0", now, u.ID, info.DeviceID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "密码已修改，其它设备已退出登录"})
}

func (a *App) hEmailCode(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	if !a.allow("emailcode:"+info.UID, 6, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作过于频繁，请稍后再试")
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
	u, err := a.userByID(info.UID)
	if err != nil || u == nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取账号信息失败")
		return
	}
	if normalizeEmail(u.Email) == email {
		writeErr(w, http.StatusBadRequest, "SAME_EMAIL", "新邮箱与当前邮箱相同")
		return
	}
	var owner string
	err = a.db.QueryRow("SELECT user_id FROM identities WHERE kind='email' AND value=?", email).Scan(&owner)
	if err == nil {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已被使用")
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	if !a.allow("codesend:change_email:"+email, 1, 60*time.Second) {
		writeErr(w, http.StatusTooManyRequests, "CODE_COOLDOWN", "验证码已发送，请 60 秒后再试")
		return
	}
	code, err := a.issueCode(email, "change_email")
	if err != nil {
		writeErr(w, http.StatusBadGateway, "MAIL_FAILED", "验证邮件发送失败，请稍后重试")
		return
	}
	writeJSON(w, http.StatusOK, a.withDevCode(map[string]any{"ok": true, "message": "验证码已发送至新邮箱", "cooldown": 60}, "change_email", email, code))
}

type changeEmailReq struct {
	Email string `json:"email"`
	Code  string `json:"code"`
}

func (a *App) hChangeEmail(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req changeEmailReq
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
	u, err := a.userByID(info.UID)
	if err != nil || u == nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取账号信息失败")
		return
	}
	if normalizeEmail(u.Email) == email {
		writeErr(w, http.StatusBadRequest, "SAME_EMAIL", "新邮箱与当前邮箱相同")
		return
	}
	if reason := a.consumeCode(email, "change_email", code); reason != "ok" {
		writeCodeErr(w, reason)
		return
	}
	now := nowMs()
	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	defer func() { _ = tx.Rollback() }()
	var owner string
	err = tx.QueryRow("SELECT user_id FROM identities WHERE kind='email' AND value=?", email).Scan(&owner)
	if err == nil && owner != info.UID {
		writeErr(w, http.StatusConflict, "EMAIL_TAKEN", "该邮箱已被使用")
		return
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误，请稍后再试")
		return
	}
	if owner == info.UID {
		// 该邮箱已是本账号的邮箱（极少见：并发重复提交）——直接成功
		_ = tx.Rollback()
		a.freshProfile(w, info.UID, nil)
		return
	}
	res, err := tx.Exec("UPDATE identities SET value=?, verified_at=?, created_at=? WHERE user_id=? AND kind='email'", email, now, now, info.UID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存失败，请稍后再试")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := tx.Exec("INSERT INTO identities(id,user_id,kind,value,verified_at,created_at) VALUES(?,?,'email',?,?,?)", newUUID(), info.UID, email, now, now); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存失败，请稍后再试")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存失败，请稍后再试")
		return
	}
	a.freshProfile(w, info.UID, nil)
}

type avatarReq struct {
	Data string `json:"data"`
}

func (a *App) hAvatarUpload(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req avatarReq
	if err := decodeJSON(w, r, 1024<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "图片过大或格式错误（头像不超过 512 KB）")
		return
	}
	data := strings.TrimSpace(req.Data)
	var ext, b64 string
	switch {
	case strings.HasPrefix(data, "data:image/png;base64,"):
		ext, b64 = ".png", data[len("data:image/png;base64,"):]
	case strings.HasPrefix(data, "data:image/jpeg;base64,"):
		ext, b64 = ".jpg", data[len("data:image/jpeg;base64,"):]
	default:
		writeErr(w, http.StatusBadRequest, "BAD_IMAGE", "仅支持 PNG 或 JPG 图片")
		return
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) == 0 {
		writeErr(w, http.StatusBadRequest, "BAD_IMAGE", "图片数据无效")
		return
	}
	if len(raw) > maxAvatarBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "头像图片不能超过 512 KB")
		return
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_IMAGE", "图片数据无效")
		return
	}
	if (ext == ".png" && format != "png") || (ext == ".jpg" && format != "jpeg") {
		writeErr(w, http.StatusBadRequest, "BAD_IMAGE", "图片格式与内容不一致")
		return
	}
	if cfg.Width < 16 || cfg.Height < 16 || cfg.Width > 512 || cfg.Height > 512 {
		writeErr(w, http.StatusBadRequest, "BAD_DIMENSIONS", "头像尺寸需在 16–512 像素之间")
		return
	}
	dir := a.avatarDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		writeErr(w, http.StatusInternalServerError, "IO_ERROR", "保存头像失败")
		return
	}
	a.removeAvatarFiles(info.UID)
	dst := filepath.Join(dir, info.UID+ext)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		writeErr(w, http.StatusInternalServerError, "IO_ERROR", "保存头像失败")
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		writeErr(w, http.StatusInternalServerError, "IO_ERROR", "保存头像失败")
		return
	}
	if _, err := a.db.Exec("UPDATE users SET avatar_file=?, avatar_ver=avatar_ver+1 WHERE id=?", info.UID+ext, info.UID); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存头像失败")
		return
	}
	a.freshProfile(w, info.UID, nil)
}

func (a *App) hAvatarDelete(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	a.removeAvatarFiles(info.UID)
	if _, err := a.db.Exec("UPDATE users SET avatar_file='', avatar_ver=avatar_ver+1 WHERE id=?", info.UID); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存失败，请稍后再试")
		return
	}
	a.freshProfile(w, info.UID, nil)
}

func (a *App) hServeAvatar(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if uid == "" || strings.ContainsAny(uid, `/\..`) {
		http.NotFound(w, r)
		return
	}
	var file string
	var ver int64
	err := a.db.QueryRow("SELECT avatar_file,avatar_ver FROM users WHERE id=?", uid).Scan(&file, &ver)
	if err != nil || file == "" {
		http.NotFound(w, r)
		return
	}
	etag := `"` + uid + "-" + itoa64(ver) + `"`
	if inm := r.Header.Get("If-None-Match"); inm != "" && strings.Contains(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	raw, err := os.ReadFile(filepath.Join(a.avatarDir(), filepath.Base(file)))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := "image/png"
	if strings.HasSuffix(file, ".jpg") {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("ETag", etag)
	_, _ = w.Write(raw)
}

func (a *App) hListDevices(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	rows, err := a.db.Query("SELECT id,name,created_at,last_seen_at FROM devices WHERE user_id=? AND revoked_at=0 ORDER BY last_seen_at DESC", info.UID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取设备列表失败")
		return
	}
	defer rows.Close()
	list := make([]any, 0, 4)
	for rows.Next() {
		var id, name string
		var created, seen int64
		if err := rows.Scan(&id, &name, &created, &seen); err != nil {
			continue
		}
		list = append(list, map[string]any{
			"id": id, "name": name, "createdAt": created, "lastSeenAt": seen, "current": id == info.DeviceID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "devices": list})
}

func (a *App) hRevokeDevice(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "缺少设备 ID")
		return
	}
	res, err := a.db.Exec("UPDATE devices SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at=0", nowMs(), id, info.UID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "操作失败，请稍后再试")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "设备不存在或已下线")
		return
	}
	_, _ = a.db.Exec("DELETE FROM push_subscriptions WHERE device_id=? AND user_id=?", id, info.UID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type deleteAccountReq struct {
	Password string `json:"password"`
}

func (a *App) hDeleteAccount(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req deleteAccountReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	u, err := a.userByID(info.UID)
	if err != nil || u == nil || !verifyPassword(req.Password, u.PassHash) {
		writeErr(w, http.StatusForbidden, "INVALID_CREDENTIALS", "密码不正确")
		return
	}
	emailRows, _ := a.db.Query("SELECT value FROM identities WHERE user_id=? AND kind='email'", info.UID)
	var emails []string
	if emailRows != nil {
		for emailRows.Next() {
			var v string
			if emailRows.Scan(&v) == nil {
				emails = append(emails, v)
			}
		}
		_ = emailRows.Close()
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
		"DELETE FROM push_subscriptions WHERE user_id=?",
		"DELETE FROM push_sent WHERE user_id=?",
		"DELETE FROM devices WHERE user_id=?",
		"DELETE FROM identities WHERE user_id=?",
		"DELETE FROM users WHERE id=?",
	} {
		if _, err := tx.Exec(q, info.UID); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注销失败，请稍后再试")
			return
		}
	}
	for _, em := range emails {
		_, _ = tx.Exec("DELETE FROM verification_codes WHERE target=?", em)
	}
	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "注销失败，请稍后再试")
		return
	}
	a.removeAvatarFiles(info.UID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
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
