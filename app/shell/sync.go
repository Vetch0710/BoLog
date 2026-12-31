package main

import (
	"encoding/json"
	"sync"
	"time"
)

/** 本地文档读写与保存共用一把锁，避免同步写回与界面保存互相踩 */
var storeMu sync.Mutex

/**
 * v2.0 同步管理器（本地优先 + 后台自动同步）：
 * - 界面永远只读写本地文件；同步在后台进行，不阻塞操作
 * - 触发：保存后防抖 1.5s、每 25s 定时拉取、登录后、联网恢复/失败重试（5s→60s 退避）、窗口聚焦（由前端触发 SyncNow）
 * - 状态：synced / pending / syncing / offline / needLogin / loggedOut（供左下角与个人信息页展示）
 */
type syncManager struct {
	mu sync.Mutex // 串行化同步操作
	st *Storage
	am *accountManager

	stMu       sync.Mutex
	seq        int64 // 每次远端数据落盘 +1；前端轮询到变化后重新加载数据
	syncing    bool
	dirty      bool
	lastErr    string // "" / "OFFLINE" / "RELOGIN" / "ERROR"
	conflict   bool
	failCount  int
	wake       chan struct{}
	stop       chan struct{}
	stopOnce   sync.Once
	started    bool
}

func newSyncManager(st *Storage, am *accountManager) *syncManager {
	return &syncManager{st: st, am: am, wake: make(chan struct{}, 1), stop: make(chan struct{})}
}

func emptySyncBody() stateBody {
	return stateBody{SchemaVersion: schemaVersion, Items: []any{}, Categories: []any{}, Logs: []any{}, Anniversaries: []any{}, Recurring: []any{}, Reminders: []any{}}
}

func stateHash(body stateBody) string {
	b, _ := json.Marshal(body.toAny())
	return sha256Hex(string(b))
}

func bodyFromAny(v any) (stateBody, bool) {
	m, ok := asObject(v)
	if !ok {
		return stateBody{}, false
	}
	return stateBodyFromObj(m), true
}

func numInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

func localHasContent(body stateBody) bool {
	return len(body.Items) > 0 || len(body.Logs) > 0 || len(body.Anniversaries) > 0 || len(body.Recurring) > 0 || len(body.Reminders) > 0
}

func syncSummary(body stateBody) map[string]any {
	return map[string]any{
		"items": len(body.Items), "logs": len(body.Logs), "anniversaries": len(body.Anniversaries),
		"recurring": len(body.Recurring), "reminders": len(body.Reminders), "categories": len(body.Categories),
	}
}

/** 读取本地文档（不创建文件；文件缺失时返回稳定的空文档） */
func readLocalBodyUnlocked(st *Storage) (stateBody, string) {
	rd := st.readStateFile(st.dataFile)
	if rd.hasState {
		return rd.state, stateHash(rd.state)
	}
	empty := emptySyncBody()
	return empty, stateHash(empty)
}

func readLocalBody(st *Storage) (stateBody, string) {
	storeMu.Lock()
	defer storeMu.Unlock()
	return readLocalBodyUnlocked(st)
}

func writeLocalBody(st *Storage, body stateBody) error {
	storeMu.Lock()
	defer storeMu.Unlock()
	return writeLocalBodyUnlocked(st, body)
}

func writeLocalBodyUnlocked(st *Storage, body stateBody) error {
	if err := validateState(body.toAny(), "", time.Now()); err != nil {
		return err
	}
	return st.writeInternal(body)
}

func errSyncMap(code, msg string) map[string]any {
	return map[string]any{"ok": false, "code": code, "error": msg}
}

// ---------- 状态追踪 ----------

func (s *syncManager) bumpSeq() {
	s.stMu.Lock()
	s.seq++
	s.stMu.Unlock()
}

/** 本地数据被修改后调用（保存 / 重置 / 导入 / 替换）：标记待同步并唤醒后台同步 */
func (s *syncManager) NotifyLocalChange() {
	if !cloudEnabled {
		return
	}
	s.stMu.Lock()
	s.dirty = true
	s.stMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *syncManager) setSyncing(v bool) {
	s.stMu.Lock()
	s.syncing = v
	s.stMu.Unlock()
}

func (s *syncManager) markResult(res map[string]any) {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if res != nil && res["ok"] == true {
		s.dirty = false
		s.lastErr = ""
		s.conflict = false
		s.failCount = 0
		return
	}
	code := ""
	if res != nil {
		code, _ = res["code"].(string)
	}
	switch code {
	case "OFFLINE", "NETWORK":
		s.lastErr = "OFFLINE"
		s.conflict = false
	case "RELOGIN", "NO_AUTH":
		s.lastErr = "RELOGIN"
		s.conflict = false
	case "FIRST_SYNC_CONFLICT":
		s.lastErr = "ERROR"
		s.conflict = true
	default:
		s.lastErr = "ERROR"
		s.conflict = false
	}
	s.failCount++
}

func (s *syncManager) clearLastErr() {
	s.stMu.Lock()
	s.lastErr = ""
	s.conflict = false
	s.stMu.Unlock()
}

func (s *syncManager) statusLocked() string {
	if !s.am.active() {
		return "loggedOut"
	}
	if s.lastErr == "RELOGIN" || s.am.isNeedLogin() {
		return "needLogin"
	}
	if s.syncing {
		return "syncing"
	}
	if s.lastErr == "OFFLINE" {
		return "offline"
	}
	if s.lastErr == "ERROR" {
		if s.conflict {
			return "conflict"
		}
		return "error"
	}
	if s.dirty {
		return "pending"
	}
	return "synced"
}

/** 状态负载：在账号状态基础上补充同步状态、改动计数序号（供前端轮询） */
func (s *syncManager) State() map[string]any {
	p := s.am.statePayload()
	s.stMu.Lock()
	p["status"] = s.statusLocked()
	p["dataSeq"] = s.seq
	p["dirty"] = s.dirty
	s.stMu.Unlock()
	return p
}

func (s *syncManager) isDirty() bool {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	return s.dirty
}

func (s *syncManager) isSyncing() bool {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	return s.syncing
}

/** 账号切换 / 登录登出后复位运行状态 */
func (s *syncManager) resetStateForSwitch() {
	s.stMu.Lock()
	s.dirty = false
	s.lastErr = ""
	s.conflict = false
	s.failCount = 0
	s.stMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

/** 按本地文档哈希与上次同步记录重新判断是否有待同步改动（启动 / 续登时用） */
func (s *syncManager) recomputeDirty() {
	if !cloudEnabled || !s.am.active() {
		s.stMu.Lock()
		s.dirty = false
		s.stMu.Unlock()
		return
	}
	body, hash := readLocalBody(s.st)
	meta := s.am.snapshotMeta()
	d := false
	if meta.LastHash != "" {
		d = hash != meta.LastHash
	} else {
		d = hasUserContent(body)
	}
	s.stMu.Lock()
	s.dirty = d
	s.stMu.Unlock()
	if d {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// ---------- 远程读写辅助 ----------

/** 拉取云端文档：返回 revision、body（无数据为 nil）、错误 code */
func (s *syncManager) getRemoteDoc() (int64, *stateBody, map[string]any, string) {
	status, resp, code := s.am.authedJSON("GET", "/api/sync", nil, 60*time.Second)
	if code != "" {
		return 0, nil, resp, code
	}
	if status != 200 || resp == nil || resp["ok"] != true {
		if resp == nil {
			resp = map[string]any{"ok": false, "code": "SERVER_ERROR", "error": "服务器返回异常"}
		}
		return 0, nil, resp, "SERVER_ERROR"
	}
	rev := numInt64(resp["revision"])
	var body *stateBody
	if b, ok := bodyFromAny(resp["data"]); ok {
		body = &b
	}
	return rev, body, resp, ""
}

/** 推送整份文档（baseRevision 为期望的云端版本） */
func (s *syncManager) putRemoteDoc(body stateBody, baseRev int64) (int, map[string]any, string) {
	return s.am.authedJSON("PUT", "/api/sync", map[string]any{"baseRevision": int(baseRev), "data": body.toAny()}, 90*time.Second)
}

/** 把文档写入当前数据目录并记录同步进度（调用前 Storage 必须已切到目标目录） */
func (s *syncManager) writeDocToProfile(body stateBody, rev int64) map[string]any {
	if err := writeLocalBody(s.st, body); err != nil {
		return errSyncMap("WRITE_FAILED", "写入本地数据失败："+err.Error())
	}
	_, h := readLocalBody(s.st)
	s.am.updateSyncProgress(rev, h)
	s.bumpSeq()
	return map[string]any{"ok": true, "revision": rev}
}

/**
 * 应用服务端文档到本地并推进进度。
 * 若本地在同步期间又被改过（哈希与发起同步时不同），不覆盖本地、不推进进度，留给下次同步合并。
 */
func (s *syncManager) applyServerDoc(serverBody stateBody, rev int64, expectLocalHash string) map[string]any {
	serverHash := stateHash(serverBody)
	storeMu.Lock()
	cur, curHash := readLocalBodyUnlocked(s.st)
	defer storeMu.Unlock()
	if curHash != expectLocalHash {
		_ = cur
		return map[string]any{"ok": true, "changed": false, "revision": rev, "deferred": true}
	}
	changed := serverHash != curHash
	if changed {
		if err := writeLocalBodyUnlocked(s.st, serverBody); err != nil {
			return errSyncMap("WRITE_FAILED", "写入本地数据失败："+err.Error())
		}
	}
	s.am.updateSyncProgress(rev, serverHash)
	out := map[string]any{"ok": true, "changed": changed, "revision": rev}
	if changed {
		out["data"] = serverBody.toAny()
	}
	return out
}

func (s *syncManager) conflictResp(msg string, rev int64, remoteBody *stateBody) map[string]any {
	m := map[string]any{"ok": false, "code": "FIRST_SYNC_CONFLICT", "error": msg, "revision": rev}
	if remoteBody != nil {
		m["remoteSummary"] = syncSummary(*remoteBody)
	}
	return m
}

func (s *syncManager) pushLocked(localBody stateBody, localHash string, baseRev int64) map[string]any {
	status, resp, code := s.putRemoteDoc(localBody, baseRev)
	if code != "" {
		return mapError(code)
	}
	if status == 200 && resp != nil && resp["ok"] == true {
		serverBody, ok := bodyFromAny(resp["data"])
		if !ok {
			return errSyncMap("SERVER_ERROR", "服务器返回的数据格式不正确")
		}
		newRev := numInt64(resp["revision"])
		res := s.applyServerDoc(serverBody, newRev, localHash)
		if merged, _ := resp["merged"].(bool); merged {
			res["merged"] = true
		}
		if c, ok := resp["conflicts"].([]any); ok && len(c) > 0 {
			res["conflicts"] = c
		}
		res["pushed"] = true
		return res
	}
	if status == 409 {
		msg := "云端数据有变化，请选择使用云端或保留本地"
		if resp != nil {
			if e, ok := resp["error"].(string); ok && e != "" {
				msg = e
			}
		}
		var rb *stateBody
		if resp != nil {
			if b, ok := bodyFromAny(resp["data"]); ok {
				rb = &b
			}
		}
		rev := int64(0)
		if resp != nil {
			rev = numInt64(resp["revision"])
		}
		return s.conflictResp(msg, rev, rb)
	}
	return errFromResp(resp)
}

func (s *syncManager) syncLocked() map[string]any {
	meta := s.am.snapshotMeta()
	if !s.am.active() || !s.am.validSession() {
		return mapError("RELOGIN")
	}
	localBody, localHash := readLocalBody(s.st)
	status, resp, code := s.am.authedJSON("GET", "/api/sync", nil, 60*time.Second)
	if code != "" {
		return mapError(code)
	}
	if status != 200 || resp == nil || resp["ok"] != true {
		return errFromResp(resp)
	}
	remoteRev := numInt64(resp["revision"])
	emptyLocal := !localHasContent(localBody)

	if remoteRev == 0 {
		if emptyLocal {
			return map[string]any{"ok": true, "changed": false, "revision": 0}
		}
		return s.pushLocked(localBody, localHash, 0)
	}

	remoteBody, ok := bodyFromAny(resp["data"])
	if !ok {
		return errSyncMap("SERVER_ERROR", "云端数据格式不正确")
	}

	if meta.Revision == 0 {
		if emptyLocal {
			return s.applyServerDoc(remoteBody, remoteRev, localHash)
		}
		return s.conflictResp("云端已有数据，请选择使用云端或保留本地", remoteRev, &remoteBody)
	}
	if meta.Revision == remoteRev {
		if meta.LastHash == localHash {
			return map[string]any{"ok": true, "changed": false, "revision": remoteRev}
		}
		return s.pushLocked(localBody, localHash, meta.Revision)
	}
	if meta.Revision < remoteRev {
		if meta.LastHash == localHash {
			return s.applyServerDoc(remoteBody, remoteRev, localHash)
		}
		return s.pushLocked(localBody, localHash, meta.Revision)
	}
	// 本地记录的版本高于云端（例如服务端数据被重置 / 回滚）
	return s.conflictResp("云端数据版本比本机旧，请选择使用云端或覆盖云端", remoteRev, &remoteBody)
}

/** 同步一次并更新状态（内部使用；调用方已持有 s.mu? 否——这里是入口） */
func (s *syncManager) runSync() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !cloudEnabled {
		return cloudDisabledPayload()
	}
	if !s.am.active() {
		return mapError("NO_AUTH")
	}
	if !s.am.validSession() {
		// 令牌失效：仅标记状态，本地数据继续可用
		s.stMu.Lock()
		s.lastErr = "RELOGIN"
		s.stMu.Unlock()
		return mapError("RELOGIN")
	}
	s.setSyncing(true)
	res := s.syncLocked()
	s.setSyncing(false)
	s.markResult(res)
	return res
}

/** 绑定接口：立即同步（手动点击「立即同步」/ 前端窗口聚焦） */
func (s *syncManager) SyncNow() map[string]any {
	return s.runSync()
}

/** 登录衔接时：推送指定文档并应用服务端返回（用于上传本机 / 覆盖云端 / 合并上传） */
func (s *syncManager) pushInitial(body stateBody, baseRev int64) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := stateHash(body)
	res := s.pushLocked(body, h, baseRev)
	if res["ok"] == true {
		s.stMu.Lock()
		s.dirty = false
		s.lastErr = ""
		s.conflict = false
		s.failCount = 0
		s.stMu.Unlock()
	}
	return res
}

/** 绑定接口：冲突时选择 —— mode=cloud 用云端覆盖本地；mode=local 用本地覆盖云端 */
func (s *syncManager) Resolve(mode string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.am.active() || !s.am.validSession() {
		return mapError("RELOGIN")
	}
	s.setSyncing(true)
	defer s.setSyncing(false)
	remoteRev, remoteBody, _, code := s.getRemoteDoc()
	if code != "" {
		res := mapError(code)
		s.markResult(res)
		return res
	}
	localBody, localHash := readLocalBody(s.st)
	var res map[string]any
	switch mode {
	case "cloud":
		if remoteRev == 0 || remoteBody == nil {
			res = map[string]any{"ok": true, "changed": false, "revision": 0}
			break
		}
		r := s.applyServerDoc(*remoteBody, remoteRev, localHash)
		if r["ok"] == true {
			r["resolved"] = "cloud"
			r["changed"] = true
			r["data"] = remoteBody.toAny()
		}
		res = r
	case "local":
		r := s.pushLocked(localBody, localHash, remoteRev)
		if r["ok"] == true {
			r["resolved"] = "local"
		}
		res = r
	default:
		res = errSyncMap("BAD_REQUEST", "未知的选择")
	}
	s.markResult(res)
	return res
}

// ---------- 后台自动同步 ----------

const (
	syncDebounce   = 1500 * time.Millisecond
	syncPullPeriod = 25 * time.Second
	syncMinBackoff = 5 * time.Second
	syncMaxBackoff = 60 * time.Second
)

func (s *syncManager) retryWait() time.Duration {
	s.stMu.Lock()
	n := s.failCount
	s.stMu.Unlock()
	if n <= 0 {
		return 0
	}
	d := syncMinBackoff
	for i := 1; i < n && d < syncMaxBackoff; i++ {
		d *= 2
	}
	if d > syncMaxBackoff {
		d = syncMaxBackoff
	}
	return d
}

/** 启动后台同步协程（幂等；测试可直接调用） */
func (s *syncManager) StartAutoSync() {
	s.stMu.Lock()
	if s.started {
		s.stMu.Unlock()
		return
	}
	s.started = true
	s.stMu.Unlock()
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		var lastAttempt time.Time
		var pendingSince time.Time
		var lastErrAt time.Time
		for {
			select {
			case <-s.stop:
				return
			case <-s.wake:
			case now := <-ticker.C:
				if !cloudEnabled || !s.am.active() || !s.am.validSession() || s.isSyncing() {
					pendingSince = time.Time{}
					continue
				}
				dirty := s.isDirty()
				if dirty && pendingSince.IsZero() {
					pendingSince = now
				}
				if !dirty {
					pendingSince = time.Time{}
				}
				// 失败退避：失败后到点自动重试一次
				if !lastErrAt.IsZero() {
					if now.Sub(lastErrAt) < s.retryWait() {
						continue
					}
					// 到点重试（联网恢复 / 服务端恢复）
					res := s.runSync()
					lastAttempt = now
					if res["ok"] == true {
						lastErrAt = time.Time{}
						pendingSince = time.Time{}
					} else if c, _ := res["code"].(string); c == "RELOGIN" || c == "NO_AUTH" {
						lastErrAt = time.Time{}
					} else {
						lastErrAt = now
					}
					continue
				}
				due := false
				if dirty && !pendingSince.IsZero() && now.Sub(pendingSince) >= syncDebounce {
					due = true
				}
				if lastAttempt.IsZero() || now.Sub(lastAttempt) >= syncPullPeriod {
					due = true
				}
				if !due {
					continue
				}
				res := s.runSync()
				lastAttempt = now
				pendingSince = time.Time{}
				if res["ok"] == true || res["code"] == "FIRST_SYNC_CONFLICT" {
					lastErrAt = time.Time{}
					// 冲突或等待用户处理时不再自动轰炸；手动同步 / 重新登录后可继续
					if res["code"] == "FIRST_SYNC_CONFLICT" {
						// 进入上层的错误退避，但避免逐秒重试
						s.stMu.Lock()
						s.failCount = 3
						s.stMu.Unlock()
						lastErrAt = now
					}
				} else if c, _ := res["code"].(string); c == "RELOGIN" || c == "NO_AUTH" {
					lastErrAt = time.Time{}
				} else {
					lastErrAt = now
				}
			}
		}
	}()
}

func (s *syncManager) StopAutoSync() {
	s.stopOnce.Do(func() { close(s.stop) })
}
