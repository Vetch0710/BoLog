package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

/**
 * v2.0 会话与数据空间管理：
 * - 未登录：数据存 <根>/data.json（沿用 v1.4 的位置，升级后原有本地数据原样在这里）
 * - 已登录：数据存 <根>/profiles/<userId>/（data.json + sync.json），与其它账号完全隔离
 * - 登录衔接：账号目录已有数据 → 直接进入并同步；首次登录 → 按「本机未登录数据 / 云端数据」决定初始化/上传/拉取/合并
 * - 退出登录：先尽力同步一次；离线且还有未同步改动时提示，确认后退出；账号目录与待同步改动保留，下次登录续传
 * - 注销账号：云端数据已删，再清除本机该账号目录
 */
type sessionManager struct {
	mu   sync.Mutex
	root string
	st   *Storage
	am   *accountManager
	sm   *syncManager
}

func newSessionManager(root string, st *Storage, am *accountManager, sm *syncManager) *sessionManager {
	return &sessionManager{root: root, st: st, am: am, sm: sm}
}

func (m *sessionManager) profileDir(uid string) string {
	return filepath.Join(m.root, "profiles", uid)
}

func (m *sessionManager) hasProfileData(uid string) bool {
	if uid == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(m.profileDir(uid), "data.json")); err == nil {
		return true
	}
	return false
}

/** 启动时选择数据空间：有登录会话 → 进入该账号目录；否则 → 未登录本地目录 */
func (m *sessionManager) Boot() {
	m.mu.Lock()
	defer m.mu.Unlock()
	uid := m.am.userID()
	if uid != "" {
		dir := m.profileDir(uid)
		_ = os.MkdirAll(dir, 0755)
		m.st.setDir(dir)
		m.am.setProfileDir(dir)
		debugLog("boot profile dir=%s user=%s", dir, uid)
		m.sm.recomputeDirty()
		return
	}
	m.st.setDir(m.root)
	m.am.setProfileDir("")
	debugLog("boot local dir=%s", m.root)
	m.sm.recomputeDirty()
}

/** 未登录本地数据里是否有「用户自己的内容」（只有默认账单与默认分类时视为空） */
func hasUserContent(b stateBody) bool {
	if len(b.Logs) > 0 || len(b.Anniversaries) > 0 || len(b.Recurring) > 0 || len(b.Reminders) > 0 {
		return true
	}
	items := 0
	for _, raw := range b.Items {
		it, ok := asObject(raw)
		if !ok {
			continue
		}
		items++
		name, _ := it["name"].(string)
		typ, _ := it["type"].(string)
		if !(typ == "money" && name == ledgerName) {
			return true
		}
	}
	if items > 1 {
		return true
	}
	// 分类被调整过（隐藏/新增/删除）；完全没有数据文件时分类为空，同样视为空
	if len(b.Categories) == 0 {
		return false
	}
	if len(b.Categories) != len(defaultExpense)+len(defaultIncome) {
		return true
	}
	for _, raw := range b.Categories {
		c, ok := asObject(raw)
		if !ok {
			return true
		}
		if hidden, _ := c["hidden"].(bool); hidden {
			return true
		}
		if builtin, _ := c["builtin"].(bool); !builtin {
			return true
		}
	}
	return false
}

func (m *sessionManager) revokePending(resp map[string]any) {
	// 登录成功但未落盘（如等待用户选择合并方式 / 衔接失败）时，顺手吊销本次登录产生的设备会话
	refresh, _ := resp["refresh"].(string)
	if refresh == "" {
		return
	}
	_, _, _ = m.am.rawJSON("POST", "/api/auth/logout", "", map[string]any{"refreshToken": refresh}, 5*time.Second)
}

func (m *sessionManager) switchToProfileLocked(uid string, resp map[string]any) (string, bool) {
	pdir := m.profileDir(uid)
	if err := os.MkdirAll(pdir, 0755); err != nil {
		return "", false
	}
	m.st.setDir(pdir)
	m.am.adoptSession(resp, pdir)
	return pdir, true
}

func (m *sessionManager) rollbackToLocalLocked(pdir string, removeProfile bool) {
	m.st.setDir(m.root)
	m.am.dropSession()
	m.am.setProfileDir("")
	m.sm.resetStateForSwitch()
	if removeProfile && pdir != "" {
		_ = os.RemoveAll(pdir)
	}
}

func resultUser(resp map[string]any) map[string]any {
	u, _ := asObject(resp["user"])
	return u
}

/** 登录 / 注册成功后的统一衔接逻辑（调用方已持有 m.mu） */
func (m *sessionManager) completeLoginLocked(resp map[string]any, mode string) map[string]any {
	u := resultUser(resp)
	uid, _ := u["id"].(string)
	if uid == "" {
		m.revokePending(resp)
		return errSyncMap("SERVER_ERROR", "服务器返回的账号信息不完整")
	}
	// 1) 该账号在本机已有独立数据目录：直接进入，随后同步（合并 / 拉取 / 续传待同步改动）
	if m.hasProfileData(uid) {
		pdir, ok := m.switchToProfileLocked(uid, resp)
		if !ok {
			m.revokePending(resp)
			return errSyncMap("IO_ERROR", "无法创建账号数据目录")
		}
		_ = pdir
		m.sm.resetStateForSwitch()
		syncRes := m.sm.runSync() // 立即尝试对账（失败也不影响进入本地数据）
		out := map[string]any{"ok": true, "mode": "resume", "user": u, "needReload": true}
		if syncRes["ok"] == true {
			if changed, _ := syncRes["changed"].(bool); changed {
				out["synced"] = true
			}
		}
		return out
	}

	// 2) 首次在此设备登录该账号
	anonBody, _ := readLocalBody(m.st)
	anonHas := hasUserContent(anonBody)

	access, _ := resp["access"].(string)
	status, remoteResp, err := m.am.rawJSON("GET", "/api/sync", access, nil, 30*time.Second)
	if err != nil {
		m.revokePending(resp)
		return netErr(err)
	}
	if status != 200 || remoteResp == nil || remoteResp["ok"] != true {
		m.revokePending(resp)
		return errSyncMap("SERVER_ERROR", "读取云端数据失败，请稍后重试")
	}
	remoteRev := numInt64(remoteResp["revision"])
	var cloudBody stateBody
	cloudHas := false
	if remoteRev > 0 {
		if b, ok := bodyFromAny(remoteResp["data"]); ok {
			cloudBody = b
			cloudHas = true
		}
	}

	// 两边都有内容，且用户还没选处理方式：让界面弹选择（不落盘会话）
	if anonHas && cloudHas && mode == "" {
		m.revokePending(resp)
		return map[string]any{
			"ok": false, "code": "MERGE_REQUIRED",
			"error":          "本机未登录数据与云端账号都有内容",
			"localSummary":   syncSummary(anonBody),
			"remoteSummary":  syncSummary(cloudBody),
			"remoteRevision": remoteRev,
		}
	}

	// 决定最终要写入账号目录的文档与推送基准
	var finalBody stateBody
	var baseRev int64
	appliedMode := ""
	var mergeConflicts []string
	switch {
	case anonHas && cloudHas:
		switch mode {
		case "cloud":
			finalBody = cloudBody
			appliedMode = "usedCloud"
		case "local":
			finalBody = anonBody
			baseRev = remoteRev
			appliedMode = "overwroteCloud"
		case "merge":
			merged, conflicts := docMergeLogin(cloudBody, anonBody)
			finalBody = merged
			baseRev = remoteRev
			appliedMode = "merged"
			mergeConflicts = conflicts
		default:
			m.revokePending(resp)
			return errSyncMap("BAD_REQUEST", "未知的处理方式")
		}
	case anonHas && !cloudHas:
		finalBody = anonBody
		baseRev = 0
		appliedMode = "uploadedLocal"
	case !anonHas && cloudHas:
		finalBody = cloudBody
		appliedMode = "usedCloud"
	default: // 两边都空：用当前本机初始数据建立云端第一版
		finalBody = anonBody
		baseRev = 0
		appliedMode = "initialized"
	}

	pdir, ok := m.switchToProfileLocked(uid, resp)
	if !ok {
		m.revokePending(resp)
		return errSyncMap("IO_ERROR", "无法创建账号数据目录")
	}

	// 仅拉取云端（不推送）：写入并设置进度即可
	if appliedMode == "usedCloud" {
		res := m.sm.writeDocToProfile(finalBody, remoteRev)
		if res["ok"] != true {
			m.rollbackToLocalLocked(pdir, true)
			return map[string]any{"ok": false, "code": "WRITE_FAILED", "error": "写入账号数据失败，请重试"}
		}
		m.sm.resetStateForSwitch()
		return map[string]any{"ok": true, "mode": appliedMode, "user": u, "needReload": true}
	}

	// 需要上传：先把文档写入账号目录，再推送；失败则回滚（保持未登录状态，不动未登录数据）
	if err := writeLocalBody(m.st, finalBody); err != nil {
		m.rollbackToLocalLocked(pdir, true)
		return map[string]any{"ok": false, "code": "WRITE_FAILED", "error": "写入账号数据失败，请重试"}
	}
	pushRes := m.sm.pushInitial(finalBody, baseRev)
	if pushRes["ok"] == true && len(mergeConflicts) > 0 {
		pushRes["conflicts"] = mergeConflicts
	}
	if pushRes["ok"] != true {
		code, _ := pushRes["code"].(string)
		msg, _ := pushRes["error"].(string)
		m.rollbackToLocalLocked(pdir, true)
		if code == "" {
			code = "SYNC_FAILED"
		}
		return map[string]any{"ok": false, "code": code, "error": "登录成功，但数据同步失败：" + msg}
	}
	m.sm.resetStateForSwitch()
	out := map[string]any{"ok": true, "mode": appliedMode, "user": u, "needReload": true}
	if c, ok := pushRes["conflicts"].([]string); ok && len(c) > 0 {
		out["conflicts"] = c
	} else if c, ok := pushRes["conflicts"].([]any); ok && len(c) > 0 {
		out["conflicts"] = c
	}
	return out
}

/** 登录（identifier 为用户名或邮箱；mode 用于首次登录且两边都有内容时选择处理方式） */
func (m *sessionManager) Login(identifier, password, mode string) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.am.active() {
		return errSyncMap("ALREADY_LOGGED_IN", "请先退出当前账号，再登录其他账号")
	}
	resp := m.am.LoginRaw(identifier, password)
	if resp["ok"] != true {
		return resp
	}
	return m.completeLoginLocked(resp, strings.TrimSpace(mode))
}

/**
 * 重新登录（登录已过期时）：
 * - 同一账号：只刷新令牌，继续使用原账号数据空间，立即对账同步
 * - 换了一个账号：先回到未登录空间，再按新账号的首次登录流程处理
 */
func (m *sessionManager) Relogin(identifier, password string) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.am.active() {
		return errSyncMap("NO_AUTH", "当前未登录")
	}
	resp := m.am.LoginRaw(identifier, password)
	if resp["ok"] != true {
		return resp
	}
	u := resultUser(resp)
	newUID, _ := u["id"].(string)
	oldUID := m.am.userID()
	if newUID == oldUID && newUID != "" {
		pdir := m.profileDir(oldUID)
		m.st.setDir(pdir)
		m.am.adoptSession(resp, pdir)
		m.sm.resetStateForSwitch()
		m.sm.recomputeDirty()
		_ = m.sm.runSync()
		return map[string]any{"ok": true, "mode": "relogin", "user": u, "needReload": true}
	}
	// 登录成了另一个账号：先把旧账号退出回本地空间（旧账号数据目录保留），再按新账号衔接
	m.st.setDir(m.root)
	m.am.dropSession()
	m.am.setProfileDir("")
	m.sm.resetStateForSwitch()
	return m.completeLoginLocked(resp, "")
}

/** 注册并直接登录（邮箱验证码已在服务端校验通过） */
func (m *sessionManager) Register(username, password, email, code string, agree bool, mode string) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.am.active() {
		return errSyncMap("ALREADY_LOGGED_IN", "请先退出当前账号，再注册新账号")
	}
	resp := m.am.Register(username, password, email, code, agree)
	if resp["ok"] != true {
		return resp
	}
	return m.completeLoginLocked(resp, strings.TrimSpace(mode))
}

/**
 * 退出登录。
 * force=false：先尽力同步一次；若仍有未同步改动（离线 / 失败），返回 PENDING_SYNC 让界面确认；
 * force=true：直接退出（未同步改动仍保留在账号目录，下次登录自动续传）。
 */
func (m *sessionManager) Logout(force bool) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.am.active() {
		return map[string]any{"ok": true, "loggedIn": false}
	}
	pending := false
	if m.am.validSession() {
		res := m.sm.runSync()
		if res["ok"] == true {
			pending = false
		} else {
			pending = m.sm.isDirty()
		}
	} else {
		pending = m.sm.isDirty()
	}
	if pending && !force {
		return map[string]any{"ok": false, "code": "PENDING_SYNC", "pending": true, "error": "还有改动尚未同步到云端"}
	}
	// 吊销当前设备的服务端会话（尽力而为；离线也不阻塞退出）
	m.am.revokeCurrentSession()
	m.st.setDir(m.root)
	m.am.dropSession()
	m.am.setProfileDir("")
	m.sm.resetStateForSwitch()
	return map[string]any{"ok": true, "loggedIn": false, "pending": pending}
}

/** 注销账号：服务端删除后，清除本机该账号的数据目录与会话，回到未登录本地空间 */
func (m *sessionManager) DeleteAccount(password string) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.am.active() {
		return mapError("NO_AUTH")
	}
	res := m.am.DeleteAccountRemote(password)
	if res["ok"] != true {
		return res
	}
	uid := m.am.userID()
	pdir := m.profileDir(uid)
	m.st.setDir(m.root)
	m.am.dropSession()
	m.am.setProfileDir("")
	m.sm.resetStateForSwitch()
	if pdir != "" {
		_ = os.RemoveAll(pdir)
	}
	return map[string]any{"ok": true}
}
