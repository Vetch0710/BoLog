package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const historyKeep = 30

type syncPutReq struct {
	BaseRevision int             `json:"baseRevision"`
	Data         json.RawMessage `json:"data"`
}

func parseStateJSONBytes(b []byte) stateBody {
	var obj any
	if err := json.Unmarshal(b, &obj); err != nil {
		return stateBody{SchemaVersion: schemaVersion}
	}
	m, _ := asObject(obj)
	return stateBodyFromObj(m)
}

func jsonEq(a, b any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ab, bb)
}

func updatedAtOf(v any) float64 {
	m, ok := asObject(v)
	if !ok {
		return 0
	}
	n, _ := isFiniteNumber(m["updatedAt"])
	return n
}

func entityName(v any) string {
	m, ok := asObject(v)
	if !ok {
		return "?"
	}
	if n, ok := m["name"].(string); ok && n != "" {
		return n
	}
	if id, ok := m["id"].(string); ok && len(id) > 8 {
		return id[:8]
	}
	return "?"
}

type mergeSlot struct {
	b, c, l          any
	hasB, hasC, hasL bool
}

/** 按实体 id 三方合并一组集合（仅一边相对 base 改动则取该边；两边都改取较新 / 云端优先并记冲突） */
func mergeCollection(baseArr, cloudArr, localArr []any, label string, noUpdatedAtPrefersCloud bool) ([]any, []string) {
	slots := map[string]*mergeSlot{}
	var order []string
	add := func(arr []any, which byte) {
		for _, raw := range arr {
			obj, ok := asObject(raw)
			if !ok {
				continue
			}
			id, _ := obj["id"].(string)
			if id == "" {
				continue
			}
			sl := slots[id]
			if sl == nil {
				sl = &mergeSlot{}
				slots[id] = sl
				order = append(order, id)
			}
			switch which {
			case 'b':
				sl.b, sl.hasB = raw, true
			case 'c':
				sl.c, sl.hasC = raw, true
			case 'l':
				sl.l, sl.hasL = raw, true
			}
		}
	}
	add(cloudArr, 'c')
	add(localArr, 'l')
	add(baseArr, 'b')

	out := make([]any, 0, len(order))
	var conflicts []string
	conflict := func(msg string) { conflicts = append(conflicts, msg) }
	resolveBoth := func(a, b any) any {
		if noUpdatedAtPrefersCloud {
			conflict(label + "「" + entityName(b) + "」两边都改过，已以云端为准")
			return b
		}
		if updatedAtOf(a) > updatedAtOf(b) {
			conflict(label + "「" + entityName(a) + "」两边都改过，已保留较新的本地版本")
			return a
		}
		conflict(label + "「" + entityName(b) + "」两边都改过，已保留较新的云端版本")
		return b
	}

	for _, id := range order {
		sl := slots[id]
		if !sl.hasB {
			// 两边各自新增（同一 id 极少见）
			switch {
			case sl.hasC && sl.hasL:
				if jsonEq(sl.c, sl.l) {
					out = append(out, sl.c)
				} else {
					out = append(out, resolveBoth(sl.l, sl.c))
				}
			case sl.hasC:
				out = append(out, sl.c)
			case sl.hasL:
				out = append(out, sl.l)
			}
			continue
		}
		switch {
		case sl.hasC && sl.hasL && jsonEq(sl.c, sl.l):
			out = append(out, sl.c)
		case sl.hasC && !sl.hasL:
			if jsonEq(sl.b, sl.c) {
				// 云端未变，本地删除
			} else {
				out = append(out, sl.c)
				conflict(label + "「" + entityName(sl.c) + "」本地删除与云端修改冲突，已保留云端")
			}
		case !sl.hasC && sl.hasL:
			if jsonEq(sl.b, sl.l) {
				// 本地未变，云端删除
			} else {
				out = append(out, sl.l)
				conflict(label + "「" + entityName(sl.l) + "」云端删除与本地修改冲突，已保留本地")
			}
		case sl.hasC && sl.hasL:
			if jsonEq(sl.b, sl.c) {
				out = append(out, sl.l)
			} else if jsonEq(sl.b, sl.l) {
				out = append(out, sl.c)
			} else {
				out = append(out, resolveBoth(sl.l, sl.c))
			}
		}
	}
	return out, conflicts
}

func mergeStates(base, cloud, local stateBody) (stateBody, []string) {
	var conflicts []string
	items, c1 := mergeCollection(base.Items, cloud.Items, local.Items, "事项", false)
	conflicts = append(conflicts, c1...)
	cats, c2 := mergeCollection(base.Categories, cloud.Categories, local.Categories, "分类", true)
	conflicts = append(conflicts, c2...)
	logs, c3 := mergeCollection(base.Logs, cloud.Logs, local.Logs, "记录", false)
	conflicts = append(conflicts, c3...)
	anns, c4 := mergeCollection(base.Anniversaries, cloud.Anniversaries, local.Anniversaries, "日子", false)
	conflicts = append(conflicts, c4...)
	recurring, c5 := mergeCollection(base.Recurring, cloud.Recurring, local.Recurring, "周期账单", false)
	conflicts = append(conflicts, c5...)
	reminders, c6 := mergeCollection(base.Reminders, cloud.Reminders, local.Reminders, "提醒", false)
	conflicts = append(conflicts, c6...)
	merged := stateBody{SchemaVersion: schemaVersion, Items: items, Categories: cats, Logs: logs, Anniversaries: anns, Recurring: nonNil(recurring), Reminders: nonNil(reminders)}
	return merged, conflicts
}

// ---------- handlers ----------

func (a *App) hSyncGet(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var rev int64
	var dataJSON string
	var updated int64
	err := a.db.QueryRow("SELECT revision,data_json,updated_at FROM sync_docs WHERE user_id=?", info.UID).Scan(&rev, &dataJSON, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": 0, "data": nil, "updatedAt": 0})
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取云端数据失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": rev, "data": json.RawMessage(dataJSON), "updatedAt": updated})
}

func (a *App) hSyncPut(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req syncPutReq
	limit := a.cfg.MaxBody + (1 << 20)
	if err := decodeJSON(w, r, limit, &req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "数据超过 20 MB 上限")
			return
		}
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	if req.BaseRevision < 0 || len(req.Data) == 0 {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "缺少 data 或 baseRevision 无效")
		return
	}
	var raw any
	if err := json.Unmarshal(req.Data, &raw); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "数据不是有效的 JSON")
		return
	}
	nrm := normalizeState(raw)
	if err := validateState(nrm.toAny(), "", time.Now()); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "数据校验失败："+err.Error())
		return
	}
	dataJSON, err := json.Marshal(nrm.toAny())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SERVER_ERROR", "数据编码失败")
		return
	}
	if int64(len(dataJSON)) > a.cfg.MaxBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "数据超过 20 MB 上限")
		return
	}

	tx, err := a.db.Begin()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "数据库错误")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var curRev int64
	var curJSON string
	err = tx.QueryRow("SELECT revision,data_json FROM sync_docs WHERE user_id=?", info.UID).Scan(&curRev, &curJSON)
	now := nowMs()
	newRev := int64(0)
	respData := dataJSON
	merged := false
	var conflicts []string
	log2 := func(msg string) {}

	writeStored := func(tx *sql.Tx, data []byte, rev int64) error {
		if curRev == 0 && err == sql.ErrNoRows {
			if _, e := tx.Exec("INSERT INTO sync_docs(user_id,revision,data_json,updated_at,size_bytes) VALUES(?,?,?,?,?)", info.UID, rev, string(data), now, len(data)); e != nil {
				return e
			}
		} else {
			if _, e := tx.Exec("UPDATE sync_docs SET revision=?,data_json=?,updated_at=?,size_bytes=? WHERE user_id=?", rev, string(data), now, len(data), info.UID); e != nil {
				return e
			}
		}
		if _, e := tx.Exec("INSERT INTO sync_history(user_id,revision,data_json,created_at) VALUES(?,?,?,?)", info.UID, rev, string(data), now); e != nil {
			return e
		}
		_, _ = tx.Exec("DELETE FROM sync_history WHERE user_id=? AND revision<=?", info.UID, rev-historyKeep)
		_, _ = tx.Exec("DELETE FROM sync_history WHERE user_id=? AND created_at<?", info.UID, now-int64((90*24*time.Hour).Milliseconds()))
		return nil
	}
	conflictOut := func(status int, code, msg string, rev int64, data string) {
		m := map[string]any{"ok": false, "code": code, "error": msg, "revision": rev}
		if data != "" {
			m["data"] = json.RawMessage(data)
		}
		if len(conflicts) > 0 {
			m["conflicts"] = conflicts
		}
		writeJSON(w, status, m)
	}

	switch {
	case errors.Is(err, sql.ErrNoRows):
		if req.BaseRevision != 0 {
			conflictOut(http.StatusConflict, "CONFLICT", "云端数据不存在，请同步后重试", 0, "")
			return
		}
		newRev = 1
		if err := writeStored(tx, dataJSON, newRev); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存云端数据失败")
			return
		}
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取云端数据失败")
		return
	case int64(req.BaseRevision) == curRev:
		newRev = curRev + 1
		if err := writeStored(tx, dataJSON, newRev); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存云端数据失败")
			return
		}
	case int64(req.BaseRevision) > curRev:
		conflictOut(http.StatusConflict, "CONFLICT", "本地版本号高于云端，请重新同步", curRev, curJSON)
		return
	default:
		// 落后于云端：需要 base 快照做三方合并
		if req.BaseRevision == 0 {
			conflictOut(http.StatusConflict, "FIRST_SYNC_CONFLICT", "云端已有数据，请选择使用云端或保留本地", curRev, curJSON)
			return
		}
		var baseJSON string
		errB := tx.QueryRow("SELECT data_json FROM sync_history WHERE user_id=? AND revision=?", info.UID, req.BaseRevision).Scan(&baseJSON)
		if errB != nil {
			conflictOut(http.StatusConflict, "CONFLICT", "云端历史版本已过期，请选择使用云端或保留本地", curRev, curJSON)
			return
		}
		baseBody := parseStateJSONBytes([]byte(baseJSON))
		cloudBody := parseStateJSONBytes([]byte(curJSON))
		mergedBody, cfl := mergeStates(baseBody, cloudBody, nrm)
		conflicts = cfl
		if err := validateState(mergedBody.toAny(), "", time.Now()); err != nil {
			conflictOut(http.StatusConflict, "CONFLICT", "自动合并未通过校验，请选择使用云端或保留本地", curRev, curJSON)
			return
		}
		mergedBytes, errM := json.Marshal(mergedBody.toAny())
		if errM != nil || int64(len(mergedBytes)) > a.cfg.MaxBody {
			conflictOut(http.StatusConflict, "CONFLICT", "合并后数据超过大小上限或编码失败，请选择使用云端或保留本地", curRev, curJSON)
			return
		}
		newRev = curRev + 1
		if err := writeStored(tx, mergedBytes, newRev); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存云端数据失败")
			return
		}
		respData = mergedBytes
		merged = true
	}

	if err := tx.Commit(); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存云端数据失败")
		return
	}
	_ = log2
	out := map[string]any{"ok": true, "revision": newRev, "data": json.RawMessage(respData), "merged": merged}
	if conflicts == nil {
		out["conflicts"] = []string{}
	} else {
		out["conflicts"] = conflicts
	}
	writeJSON(w, http.StatusOK, out)
}

var _ = fmt.Sprintf
