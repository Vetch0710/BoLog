package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

/** 本地文档读写与保存共用一把锁，避免同步写回与界面保存互相踩 */
var storeMu sync.Mutex

type syncManager struct {
	mu sync.Mutex
	st *Storage
	am *accountManager
}

func newSyncManager(st *Storage, am *accountManager) *syncManager {
	return &syncManager{st: st, am: am}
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
	return map[string]any{"items": len(body.Items), "logs": len(body.Logs), "anniversaries": len(body.Anniversaries), "recurring": len(body.Recurring), "reminders": len(body.Reminders)}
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

/**
 * 把服务端文档落到本地并更新同步进度。
 * 若发现本地在同步期间又被改过（哈希与发起同步时不同），不覆盖本地、不推进进度，留给下次同步合并。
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
	// 注意：释放 storeMu 前更新进度也可以；updateSyncProgress 内部只锁账号管理器，不会反向拿 storeMu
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

func (s *syncManager) pushLocked(localBody stateBody, localHash string, baseRev int) map[string]any {
	status, resp, code := s.am.authedJSON("PUT", "/api/sync", map[string]any{"baseRevision": baseRev, "data": localBody.toAny()}, 90*time.Second)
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
	snap := s.am.snapshot()
	if snap.RefreshToken == "" || snap.UserID == "" {
		return mapError("NO_AUTH")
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

	if snap.Revision == 0 {
		if emptyLocal {
			return s.applyServerDoc(remoteBody, remoteRev, localHash)
		}
		return s.conflictResp("云端已有数据，请选择使用云端或保留本地", remoteRev, &remoteBody)
	}
	if snap.Revision == remoteRev {
		if snap.LastHash == localHash {
			return map[string]any{"ok": true, "changed": false, "revision": remoteRev}
		}
		return s.pushLocked(localBody, localHash, int(remoteRev))
	}
	if snap.Revision < remoteRev {
		if snap.LastHash == localHash {
			return s.applyServerDoc(remoteBody, remoteRev, localHash)
		}
		return s.pushLocked(localBody, localHash, int(snap.Revision))
	}
	// 本地记录的版本高于云端（例如服务端数据被重置 / 回滚）
	return s.conflictResp("云端数据版本比本机旧，请选择使用云端或覆盖云端", remoteRev, &remoteBody)
}

/** 绑定接口：立即同步（读云端 + 必要时上传或合并） */
func (s *syncManager) SyncNow() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncLocked()
}

/** 绑定接口：首次登录出现冲突时选择 —— mode=cloud 用云端覆盖本地；mode=local 用本地覆盖云端 */
func (s *syncManager) Resolve(mode string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := s.am.snapshot()
	if snap.RefreshToken == "" || snap.UserID == "" {
		return mapError("NO_AUTH")
	}
	status, resp, code := s.am.authedJSON("GET", "/api/sync", nil, 60*time.Second)
	if code != "" {
		return mapError(code)
	}
	if status != 200 || resp == nil || resp["ok"] != true {
		return errFromResp(resp)
	}
	remoteRev := numInt64(resp["revision"])
	localBody, localHash := readLocalBody(s.st)
	switch mode {
	case "cloud":
		if remoteRev == 0 || resp["data"] == nil {
			return map[string]any{"ok": true, "changed": false, "revision": 0}
		}
		rb, ok := bodyFromAny(resp["data"])
		if !ok {
			return errSyncMap("SERVER_ERROR", "云端数据格式不正确")
		}
		res := s.applyServerDoc(rb, remoteRev, localHash)
		if res["ok"] == true {
			res["resolved"] = "cloud"
			res["changed"] = true
			res["data"] = rb.toAny()
		}
		return res
	case "local":
		res := s.pushLocked(localBody, localHash, int(remoteRev))
		if res["ok"] == true {
			res["resolved"] = "local"
		}
		return res
	default:
		return errSyncMap("BAD_REQUEST", "未知的选择")
	}
}

/** 绑定接口：同步状态（设置页展示用） */
func (s *syncManager) State() map[string]any {
	p := s.am.statePayload()
	snap := s.am.snapshot()
	p["revision"] = snap.Revision
	p["lastSyncAt"] = snap.LastSyncAt
	return p
}

var _ = errors.New
var _ = os.Getenv
var _ = filepath.Join
var _ = time.Now
