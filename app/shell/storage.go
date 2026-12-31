package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

/**
 * BoLog 本地存储层（从旧版 Electron 外壳的 storage.js 移植，行为对齐）
 * - 数据文件：<dataDir>/data.json（format: bolog-data, schemaVersion: 1）
 * - 上一版备份：<dataDir>/data.bak.json
 * - 写入：先写 .tmp → fsync → 备份当前有效文件到 .bak → rename 原子替换
 * - 备份导出 / 导入校验：format bolog-backup, version 1
 */

type stateBody struct {
	SchemaVersion int   `json:"schemaVersion"`
	Items         []any `json:"items"`
	Categories    []any `json:"categories"`
	Logs          []any `json:"logs"`
	Anniversaries []any `json:"anniversaries"`
	Recurring     []any `json:"recurring"`
	Reminders     []any `json:"reminders"`
}

type dataDoc struct {
	Format        string `json:"format"`
	SchemaVersion int    `json:"schemaVersion"`
	Items         []any  `json:"items"`
	Categories    []any  `json:"categories"`
	Logs          []any  `json:"logs"`
	Anniversaries []any  `json:"anniversaries"`
	Recurring     []any  `json:"recurring"`
	Reminders     []any  `json:"reminders"`
}

type backupDoc struct {
	Format     string    `json:"format"`
	Version    int       `json:"version"`
	ExportedAt string    `json:"exportedAt"`
	Data       stateBody `json:"data"`
}

type Storage struct {
	dataDir  string
	dataFile string
	bakFile  string
	tmpFile  string
}

func newStorage(dataDir string) *Storage {
	s := &Storage{}
	s.setDir(dataDir)
	return s
}

/** 切换数据目录：未登录时指向数据根目录，登录后指向 profiles/<userId>（切换后自动切换 data.json 等路径） */
func (s *Storage) setDir(dataDir string) {
	s.dataDir = dataDir
	s.dataFile = filepath.Join(dataDir, "data.json")
	s.bakFile = filepath.Join(dataDir, "data.bak.json")
	s.tmpFile = filepath.Join(dataDir, "data.json.tmp")
}

func nowMs() int64 { return time.Now().UnixMilli() }

func uuidV4() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

/** 生成默认分类集合（内置支出 10 + 收入 6） */
func createDefaultCategories(now int64) []any {
	out := make([]any, 0, len(defaultExpense)+len(defaultIncome))
	for i, name := range defaultExpense {
		out = append(out, map[string]any{
			"id": uuidV4(), "name": name, "kind": "expense", "hidden": false, "builtin": true,
			"createdAt": float64(now + int64(i)),
		})
	}
	for i, name := range defaultIncome {
		out = append(out, map[string]any{
			"id": uuidV4(), "name": name, "kind": "income", "hidden": false, "builtin": true,
			"createdAt": float64(now + 100 + int64(i)),
		})
	}
	return out
}

func createInitialState(now int64) stateBody {
	return stateBody{
		SchemaVersion: schemaVersion,
		Items:         []any{},
		Categories:    createDefaultCategories(now),
		Logs:          []any{},
		Anniversaries: []any{},
		Recurring:     []any{},
		Reminders:     []any{},
	}
}

/** 给首次启动的初始数据带上默认「账单」事项，用户不用自己再新建 */
func createFreshState(now int64) stateBody {
	st := createInitialState(now)
	ts := float64(now)
	st.Items = []any{map[string]any{
		"id": uuidV4(), "name": ledgerName, "type": "money", "unit": "", "active": true,
		"order": 1.0, "createdAt": ts, "updatedAt": ts,
	}}
	return st
}

func nonNil(a []any) []any {
	if a == nil {
		return []any{}
	}
	return a
}

func (b stateBody) toAny() map[string]any {
	return map[string]any{
		"schemaVersion": float64(b.SchemaVersion),
		"items":         nonNil(b.Items),
		"categories":    nonNil(b.Categories),
		"logs":          nonNil(b.Logs),
		"anniversaries": nonNil(b.Anniversaries),
		"recurring":     nonNil(b.Recurring),
		"reminders":     nonNil(b.Reminders),
	}
}

func stateBodyFromObj(obj map[string]any) stateBody {
	items, _ := obj["items"].([]any)
	cats, _ := obj["categories"].([]any)
	logs, _ := obj["logs"].([]any)
	anns, _ := obj["anniversaries"].([]any)
	rec, _ := obj["recurring"].([]any)
	rem, _ := obj["reminders"].([]any)
	return stateBody{
		SchemaVersion: schemaVersion,
		Items:         nonNil(items),
		Categories:    nonNil(cats),
		Logs:          nonNil(logs),
		Anniversaries: nonNil(anns),
		Recurring:     nonNil(rec),
		Reminders:     nonNil(rem),
	}
}

/** 记账只保留一个账本（v1 → v2 迁移）：旧数据 / 旧备份里若出现多个 money 事项，
 * 保留最早创建的一个启用中的记账事项（都不启用则取最早创建的），
 * 其余记账事项的记录改挂到保留项，再删除多余事项。分类与金额不动。
 */
func moneyKeeperIndex(items []any) int {
	keeper := -1
	keeperActive := false
	keeperTs := 0.0
	for i, raw := range items {
		it, ok := asObject(raw)
		if !ok {
			continue
		}
		if tp, _ := it["type"].(string); tp != "money" {
			continue
		}
		active, _ := it["active"].(bool)
		ts, _ := it["createdAt"].(float64)
		if keeper < 0 || (active && !keeperActive) || (active == keeperActive && ts < keeperTs) {
			keeper, keeperActive, keeperTs = i, active, ts
		}
	}
	return keeper
}

func mergeMoneyItems(items, logs []any) ([]any, []any, bool) {
	keeperIdx := moneyKeeperIndex(items)
	if keeperIdx < 0 {
		return items, logs, false
	}
	keeper, _ := asObject(items[keeperIdx])
	keeperID, _ := keeper["id"].(string)
	mergeSet := map[string]bool{}
	drop := map[int]bool{}
	for i, raw := range items {
		if i == keeperIdx {
			continue
		}
		it, ok := asObject(raw)
		if !ok {
			continue
		}
		if tp, _ := it["type"].(string); tp != "money" {
			continue
		}
		id, _ := it["id"].(string)
		// 缺 id 或 id 重复时保留原样，让校验层报错
		if id == "" || keeperID == "" || id == keeperID {
			continue
		}
		drop[i] = true
		mergeSet[id] = true
	}
	if len(drop) == 0 {
		return items, logs, false
	}
	newItems := make([]any, 0, len(items)-len(drop))
	for i, raw := range items {
		if !drop[i] {
			newItems = append(newItems, raw)
		}
	}
	for _, raw := range logs {
		l, ok := asObject(raw)
		if !ok {
			continue
		}
		if id, _ := l["itemId"].(string); mergeSet[id] {
			l["itemId"] = keeperID
		}
	}
	return newItems, logs, true
}

/** 同类型重复事项合并记录：改挂到保留项；打卡 / 记数同日冲突时保留 updatedAt 较新的一条 */
func mergeDuplicateLogs(logs []any, keeperID, keeperType string, mergeIDs map[string]bool) ([]any, bool) {
	if keeperID == "" || len(mergeIDs) == 0 {
		return logs, false
	}
	changed := false
	for _, raw := range logs {
		l, ok := asObject(raw)
		if !ok {
			continue
		}
		if id, _ := l["itemId"].(string); mergeIDs[id] {
			l["itemId"] = keeperID
			changed = true
		}
	}
	if keeperType != "check" && keeperType != "number" {
		return logs, changed
	}
	seen := map[string]int{}
	out := make([]any, 0, len(logs))
	for _, raw := range logs {
		l, ok := asObject(raw)
		if !ok {
			out = append(out, raw)
			continue
		}
		if id, _ := l["itemId"].(string); id != keeperID {
			out = append(out, raw)
			continue
		}
		date, _ := l["date"].(string)
		if idx, exists := seen[date]; exists {
			kept, _ := asObject(out[idx])
			newTs, okNew := isFiniteNumber(l["updatedAt"])
			oldTs, okOld := isFiniteNumber(kept["updatedAt"])
			if okNew && okOld && newTs > oldTs {
				out[idx] = raw
			}
			changed = true
			continue
		}
		seen[date] = len(out)
		out = append(out, raw)
	}
	return out, changed
}

/** v1 → v2：同类型同名事项去重（保留最早启用的一个，记录合并）；不同类型允许同名，不做改名 */
func dedupeLegacyItems(items, logs []any) ([]any, []any, bool) {
	changed := false
	type nameGroup struct {
		keeper  int
		members []int
	}
	groups := map[string]*nameGroup{}
	var order []string
	for i, raw := range items {
		it, ok := asObject(raw)
		if !ok {
			continue
		}
		tp, _ := it["type"].(string)
		if tp == "money" {
			continue
		}
		name, _ := it["name"].(string)
		key := tp + "\x00" + name
		g := groups[key]
		if g == nil {
			g = &nameGroup{keeper: i}
			groups[key] = g
			order = append(order, key)
		}
		g.members = append(g.members, i)
	}
	drop := map[int]bool{}
	for _, key := range order {
		g := groups[key]
		if len(g.members) <= 1 {
			continue
		}
		keeper := g.members[0]
		kIt, _ := asObject(items[keeper])
		kActive, _ := kIt["active"].(bool)
		kTs, _ := kIt["createdAt"].(float64)
		for _, idx := range g.members[1:] {
			it, _ := asObject(items[idx])
			act, _ := it["active"].(bool)
			ts, _ := it["createdAt"].(float64)
			if (act && !kActive) || (act == kActive && ts < kTs) {
				keeper, kActive, kTs = idx, act, ts
			}
		}
		kIt, _ = asObject(items[keeper])
		kID, _ := kIt["id"].(string)
		kType, _ := kIt["type"].(string)
		mergeIDs := map[string]bool{}
		for _, idx := range g.members {
			if idx == keeper {
				continue
			}
			it, _ := asObject(items[idx])
			id, _ := it["id"].(string)
			if id != "" && kID != "" && id != kID {
				mergeIDs[id] = true
				drop[idx] = true
			}
			// 缺 id / 重复 id：保留原样，交给校验层报错
		}
		if len(mergeIDs) > 0 {
			var c bool
			logs, c = mergeDuplicateLogs(logs, kID, kType, mergeIDs)
			if c {
				changed = true
			}
		}
	}
	if len(drop) == 0 {
		return items, logs, changed
	}
	changed = true
	newItems := make([]any, 0, len(items)-len(drop))
	for i, raw := range items {
		if !drop[i] {
			newItems = append(newItems, raw)
		}
	}
	return newItems, logs, true
}

/** 30 天过期清理：deletedAt 距 now ≥ 30 天的事项连同记录永久删除 */
func purgeExpiredDeletions(items, logs []any, now int64) ([]any, []any, bool) {
	cutoff := now - deleteTTLMs
	dead := map[string]bool{}
	newItems := make([]any, 0, len(items))
	for _, raw := range items {
		it, ok := asObject(raw)
		if !ok {
			newItems = append(newItems, raw)
			continue
		}
		if d, ok := isFiniteNumber(it["deletedAt"]); ok && int64(d) <= cutoff {
			if id, _ := it["id"].(string); id != "" {
				dead[id] = true
			}
			continue
		}
		newItems = append(newItems, raw)
	}
	if len(dead) == 0 {
		return items, logs, false
	}
	newLogs := make([]any, 0, len(logs))
	for _, raw := range logs {
		if l, ok := asObject(raw); ok {
			if id, _ := l["itemId"].(string); dead[id] {
				continue
			}
		}
		newLogs = append(newLogs, raw)
	}
	return newItems, newLogs, true
}

/** 就地迁移 v1 原始 JSON 对象（不补缺失字段，交给后续校验判定） */
func migrateV1Raw(obj map[string]any, now int64) bool {
	items, ok := obj["items"].([]any)
	if !ok {
		return false
	}
	logs, logsIsArr := obj["logs"].([]any)
	changed := false
	ni, nl, c := mergeMoneyItems(items, logs)
	if c {
		items, logs = ni, nl
		changed = true
	}
	// 账单固定名称
	if idx := moneyKeeperIndex(items); idx >= 0 {
		if it, ok := asObject(items[idx]); ok {
			if name, _ := it["name"].(string); name != ledgerName {
				it["name"] = ledgerName
				changed = true
			}
		}
	}
	ni, nl, c = dedupeLegacyItems(items, logs)
	if c {
		items, logs = ni, nl
		changed = true
	}
	if !changed {
		return false
	}
	obj["items"] = items
	if logsIsArr {
		obj["logs"] = logs
	}
	return true
}

func purgeExpiredRaw(obj map[string]any, now int64) bool {
	items, ok := obj["items"].([]any)
	if !ok {
		return false
	}
	logs, logsIsArr := obj["logs"].([]any)
	ni, nl, c := purgeExpiredDeletions(items, logs, now)
	if !c {
		return false
	}
	obj["items"] = ni
	if logsIsArr {
		obj["logs"] = nl
	}
	return true
}

/** v2 → v3：补 anniversaries 数组；按 createdAt 给没有 order 的事项分配排序号 */
func migrateV2Raw(obj map[string]any, now int64) bool {
	changed := false
	if v, exists := obj["anniversaries"]; !exists || v == nil {
		obj["anniversaries"] = []any{}
		changed = true
	}
	if items, ok := obj["items"].([]any); ok {
		needOrder := false
		for _, raw := range items {
			it, ok := asObject(raw)
			if !ok {
				needOrder = true
				break
			}
			if v, ok := isFiniteNumber(it["order"]); !ok || v < 0 {
				needOrder = true
				break
			}
		}
		if needOrder {
			idx := make([]int, len(items))
			for i := range items {
				idx[i] = i
			}
			createdAt := func(i int) float64 {
				it, _ := asObject(items[i])
				if it == nil {
					return 0
				}
				v, _ := isFiniteNumber(it["createdAt"])
				return v
			}
			sort.SliceStable(idx, func(a, b int) bool { return createdAt(idx[a]) < createdAt(idx[b]) })
			for rank, ii := range idx {
				if it, ok := asObject(items[ii]); ok {
					it["order"] = float64(rank)
				}
			}
			changed = true
		}
	}
	return changed
}

/** v3 → v4：日子不再分方向（纪念日 / 倒数日），过去 / 未来由日期相对今天自动判断；删除 anniversaries[].mode */
func migrateV3Raw(obj map[string]any) bool {
	anns, ok := obj["anniversaries"].([]any)
	if !ok {
		return false
	}
	changed := false
	for _, raw := range anns {
		a, ok := asObject(raw)
		if !ok {
			continue
		}
		if _, exists := a["mode"]; exists {
			delete(a, "mode")
			changed = true
		}
	}
	return changed
}

/** v4 → v5：补 recurring（周期账单）与 reminders（事件提醒）数组；事项新增的提醒字段按需省略 */
func migrateV4Raw(obj map[string]any) bool {
	changed := false
	if v, exists := obj["recurring"]; !exists || v == nil {
		obj["recurring"] = []any{}
		changed = true
	}
	if v, exists := obj["reminders"]; !exists || v == nil {
		obj["reminders"] = []any{}
		changed = true
	}
	return changed
}

/** v5 兼容归一：周期账单按「每月几号 / 每年几月几号」定义，补齐旧数据的 day/month 并去掉已废弃的 time；事件提醒时间统一为 HH:mm */
func normalizeV5Raw(obj map[string]any) bool {
	changed := false
	if list, ok := obj["recurring"].([]any); ok {
		for _, raw := range list {
			r, ok := asObject(raw)
			if !ok {
				continue
			}
			cyc, _ := r["cycle"].(string)
			nd, _ := r["nextDate"].(string)
			if cyc == "quarterly" {
				r["cycle"] = "monthly"
				cyc = "monthly"
				changed = true
			}
			if (cyc == "monthly" || cyc == "yearly") && !isIntBetween(r["day"], 1, 31) && isValidDateStr(nd) {
				r["day"] = float64(int(nd[8]-'0')*10 + int(nd[9]-'0'))
				changed = true
			}
			if cyc == "yearly" && !isIntBetween(r["month"], 1, 12) && isValidDateStr(nd) {
				r["month"] = float64(int(nd[5]-'0')*10 + int(nd[6]-'0'))
				changed = true
			}
			if _, exists := r["time"]; exists {
				delete(r, "time")
				changed = true
			}
		}
	}
	if list, ok := obj["reminders"].([]any); ok {
		for _, raw := range list {
			r, ok := asObject(raw)
			if !ok {
				continue
			}
			if t, ok := r["time"].(string); ok && len(t) == 8 && t[2] == ':' && t[5] == ':' {
				r["time"] = t[:5]
				changed = true
			}
		}
	}
	return changed
}

/** 兼容归一：旧的记账事项名称「账本」统一显示为「账单」 */
func normalizeLedgerNameRaw(obj map[string]any) bool {
	items, ok := obj["items"].([]any)
	if !ok {
		return false
	}
	changed := false
	for _, raw := range items {
		it, ok := asObject(raw)
		if !ok {
			continue
		}
		if tp, _ := it["type"].(string); tp != "money" {
			continue
		}
		if name, _ := it["name"].(string); name != ledgerName {
			it["name"] = ledgerName
			changed = true
		}
	}
	return changed
}

func normalizeState(data any) stateBody {
	obj, ok := asObject(data)
	if !ok {
		return stateBody{SchemaVersion: schemaVersion, Items: []any{}, Categories: []any{}, Logs: []any{}, Anniversaries: []any{}, Recurring: []any{}, Reminders: []any{}}
	}
	body := stateBodyFromObj(obj)
	body.Items, body.Logs, _ = purgeExpiredDeletions(body.Items, body.Logs, nowMs())
	return body
}

/** 带 2 空格缩进的 JSON 文本（不转义 HTML 字符，与旧版文件一致） */
func marshalPretty(v any) string {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return strings.TrimRight(buf.String(), "\n")
}

type stateRead struct {
	missing  bool
	corrupt  bool
	newer    bool
	newerVer int
	ioError  string
	raw      string
	state    stateBody
	hasState bool
	migrated bool
}

func (s *Storage) readStateFile(file string) stateRead {
	b, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stateRead{missing: true}
		}
		return stateRead{ioError: err.Error()}
	}
	raw := string(b)
	var parsed any
	if err := json.Unmarshal(b, &parsed); err != nil {
		return stateRead{corrupt: true, raw: raw}
	}
	obj, ok := asObject(parsed)
	if !ok || obj["format"] != dataFormat {
		return stateRead{corrupt: true, raw: raw}
	}
	sv, svOk := isFiniteNumber(obj["schemaVersion"])
	if !svOk || sv < 1 || sv != math.Trunc(sv) {
		return stateRead{corrupt: true, raw: raw}
	}
	if sv > float64(schemaVersion) {
		// 来自更新版本的 BoLog：绝不能当成损坏文件隔离/覆盖，原样报错交给用户升级
		return stateRead{newer: true, newerVer: int(sv), raw: raw}
	}
	now := time.Now()
	migrated := false
	switch {
	case sv == 1:
		migrateV1Raw(obj, now.UnixMilli())
		migrateV2Raw(obj, now.UnixMilli())
		migrateV3Raw(obj)
		migrateV4Raw(obj)
		obj["schemaVersion"] = float64(schemaVersion)
		migrated = true
	case sv == 2:
		migrateV2Raw(obj, now.UnixMilli())
		migrateV3Raw(obj)
		migrateV4Raw(obj)
		obj["schemaVersion"] = float64(schemaVersion)
		migrated = true
	case sv == 3:
		migrateV3Raw(obj)
		migrateV4Raw(obj)
		obj["schemaVersion"] = float64(schemaVersion)
		migrated = true
	case sv == 4:
		migrateV4Raw(obj)
		obj["schemaVersion"] = float64(schemaVersion)
		migrated = true
	case sv == 5:
		if migrateV4Raw(obj) {
			migrated = true
		}
	}
	if normalizeV5Raw(obj) {
		migrated = true
	}
	if normalizeLedgerNameRaw(obj) {
		migrated = true
	}
	if purgeExpiredRaw(obj, now.UnixMilli()) {
		migrated = true
	}
	body := stateBodyFromObj(obj)
	if err := validateState(body.toAny(), "", now); err != nil {
		return stateRead{corrupt: true, raw: raw}
	}
	return stateRead{raw: raw, state: body, hasState: true, migrated: migrated}
}

func (s *Storage) quarantine(raw string) string {
	name := fmt.Sprintf("data.corrupt-%d.json", nowMs())
	if err := os.WriteFile(filepath.Join(s.dataDir, name), []byte(raw), 0644); err != nil {
		return ""
	}
	return name
}

func copyFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0644)
}

func (s *Storage) writeInternal(state stateBody) error {
	if err := os.MkdirAll(s.dataDir, 0755); err != nil {
		return err
	}
	// 只备份"当前能通过校验"的 data.json，避免把损坏文件覆盖到完好的 .bak 上
	cur := s.readStateFile(s.dataFile)
	if cur.hasState {
		_ = copyFile(s.dataFile, s.bakFile)
	}
	doc := dataDoc{
		Format:        dataFormat,
		SchemaVersion: schemaVersion,
		Items:         nonNil(state.Items),
		Categories:    nonNil(state.Categories),
		Logs:          nonNil(state.Logs),
		Anniversaries: nonNil(state.Anniversaries),
		Recurring:     nonNil(state.Recurring),
		Reminders:     nonNil(state.Reminders),
	}
	text := marshalPretty(doc)
	f, err := os.OpenFile(s.tmpFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		_ = f.Close()
		_ = os.Remove(s.tmpFile)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(s.tmpFile)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(s.tmpFile)
		return err
	}
	if err := os.Rename(s.tmpFile, s.dataFile); err != nil {
		_ = os.Remove(s.tmpFile)
		return err
	}
	return nil
}

func (s *Storage) loadData() map[string]any {
	if err := os.MkdirAll(s.dataDir, 0755); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	main := s.readStateFile(s.dataFile)
	if main.newer {
		return map[string]any{"ok": false, "error": fmt.Sprintf("数据文件由更新版本的 BoLog 写入（数据版本 v%d，当前版本支持到 v%d）。请使用新版 BoLog 打开；原数据文件未被改动。", main.newerVer, schemaVersion)}
	}
	if main.hasState {
		if main.migrated {
			_ = s.writeInternal(main.state)
		}
		return map[string]any{"ok": true, "data": main.state, "source": "main"}
	}
	if main.ioError != "" {
		return map[string]any{"ok": false, "error": "读取数据文件失败：" + main.ioError}
	}

	// 主文件缺失或损坏 → 尝试 .bak
	bak := s.readStateFile(s.bakFile)
	if bak.newer {
		return map[string]any{"ok": false, "error": fmt.Sprintf("备份数据文件来自更新版本的 BoLog（数据版本 v%d，当前版本支持到 v%d）。请使用新版 BoLog 打开；原数据文件未被改动。", bak.newerVer, schemaVersion)}
	}
	if bak.hasState {
		brokenName := ""
		if main.corrupt {
			brokenName = s.quarantine(main.raw)
		}
		_ = s.writeInternal(bak.state)
		notice := "主数据文件丢失，已从上次备份恢复"
		if main.corrupt {
			notice = "主数据文件损坏，已从上次备份恢复"
			if brokenName != "" {
				notice += "（损坏文件另存为 " + brokenName + "）"
			}
		}
		return map[string]any{
			"ok": true, "data": bak.state, "source": "backup", "recovered": true, "notice": notice,
		}
	}

	// 两手都空（首次使用）或都坏
	if main.corrupt {
		brokenName := s.quarantine(main.raw)
		fresh := createFreshState(nowMs())
		if err := s.writeInternal(fresh); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
		notice := "主数据文件损坏且没有可用备份，已重新开始"
		if brokenName != "" {
			notice += "（损坏文件另存为 " + brokenName + "）"
		}
		return map[string]any{
			"ok": true, "data": fresh, "source": "new", "recovered": true, "notice": notice,
		}
	}

	fresh := createFreshState(nowMs())
	if err := s.writeInternal(fresh); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "data": fresh, "source": "new"}
}

func (s *Storage) saveData(state any) map[string]any {
	normalized := normalizeState(state)
	if err := validateState(normalized.toAny(), "", time.Now()); err != nil {
		return map[string]any{"ok": false, "error": "数据校验失败：" + err.Error()}
	}
	if err := s.writeInternal(normalized); err != nil {
		return map[string]any{"ok": false, "error": "写入失败：" + err.Error()}
	}
	return map[string]any{"ok": true, "savedAt": nowMs()}
}

/** 重置数据选项：哪些「提前设置」也一并重置；未勾选的保留 */
type resetOptions struct {
	Items      bool
	Reminders  bool
	Recurring  bool
	Categories bool
}

/** 重置数据：始终清空全部记录（打卡 / 记数 / 收支流水）与日子；按选项重置事项、事件提醒、周期账单、账单分类。
 *  全部勾选时等同于首次使用状态（只保留默认「账单」与默认分类）。 */
func (s *Storage) ResetData(opts resetOptions) map[string]any {
	res := s.loadData()
	if ok, _ := res["ok"].(bool); !ok {
		return res
	}
	cur, _ := res["data"].(stateBody)
	fresh := createFreshState(nowMs())
	next := stateBody{SchemaVersion: schemaVersion, Logs: []any{}, Anniversaries: []any{}}

	if opts.Items {
		next.Items = fresh.Items
	} else {
		kept := make([]any, 0, len(cur.Items))
		for _, raw := range cur.Items {
			it, ok := asObject(raw)
			if !ok {
				continue
			}
			if v, has := it["deletedAt"]; has && v != nil {
				continue // 已删除待清理的事项（其记录已随数据清空）一并清掉
			}
			delete(it, "remindLastDate")
			kept = append(kept, it)
		}
		next.Items = kept
	}
	if opts.Reminders {
		next.Reminders = []any{}
	} else {
		for _, raw := range cur.Reminders {
			if r, ok := asObject(raw); ok {
				delete(r, "lastNotifiedDate")
			}
		}
		next.Reminders = cur.Reminders
	}
	if opts.Recurring {
		next.Recurring = []any{}
	} else {
		for _, raw := range cur.Recurring {
			if r, ok := asObject(raw); ok {
				delete(r, "lastNotifiedDate")
			}
		}
		next.Recurring = cur.Recurring
	}
	if opts.Categories {
		next.Categories = fresh.Categories
	} else {
		next.Categories = cur.Categories
	}

	if err := validateState(next.toAny(), "", time.Now()); err != nil {
		return map[string]any{"ok": false, "error": "校验失败：" + err.Error()}
	}
	if err := s.writeInternal(next); err != nil {
		return map[string]any{"ok": false, "error": "写入失败：" + err.Error()}
	}
	return map[string]any{"ok": true, "data": next}
}

func (s *Storage) replaceData(data any) map[string]any {
	normalized := normalizeState(data)
	if err := validateState(normalized.toAny(), "", time.Now()); err != nil {
		return map[string]any{"ok": false, "error": "数据校验失败：" + err.Error()}
	}
	if err := s.writeInternal(normalized); err != nil {
		return map[string]any{"ok": false, "error": "写入失败：" + err.Error()}
	}
	return map[string]any{"ok": true, "data": normalized}
}

func buildBackup(state any) ([]byte, string) {
	now := time.Now().UTC()
	doc := backupDoc{
		Format:     backupFormat,
		Version:    backupVersion,
		ExportedAt: now.Format("2006-01-02T15:04:05.000Z"),
		Data:       normalizeState(state),
	}
	return []byte(marshalPretty(doc)), ""
}

func (s *Storage) exportBackup(state any, filePath string) map[string]any {
	normalized := normalizeState(state)
	if err := validateState(normalized.toAny(), "", time.Now()); err != nil {
		return map[string]any{"ok": false, "error": "当前数据未通过校验：" + err.Error()}
	}
	text, _ := buildBackup(normalized.toAny())
	if err := os.WriteFile(filePath, text, 0644); err != nil {
		return map[string]any{"ok": false, "error": "写入备份失败：" + err.Error()}
	}
	return map[string]any{"ok": true, "path": filePath}
}

/** 解析并校验备份文本 */
func parseBackup(text string) map[string]any {
	var obj any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		return map[string]any{"ok": false, "error": "不是有效的 JSON 文件"}
	}
	m, ok := asObject(obj)
	if !ok || m["format"] != backupFormat {
		return map[string]any{"ok": false, "error": "不是 BoLog 备份文件"}
	}
	if v, ok := isFiniteNumber(m["version"]); !ok || v != float64(backupVersion) {
		return map[string]any{"ok": false, "error": fmt.Sprintf("备份版本不受支持（需要 v%d）", backupVersion)}
	}
	d, ok := asObject(m["data"])
	if !ok {
		return map[string]any{"ok": false, "error": "备份缺少 data 字段"}
	}
	now := time.Now()
	if sv, okSv := isFiniteNumber(d["schemaVersion"]); okSv {
		if sv > float64(schemaVersion) {
			return map[string]any{"ok": false, "error": fmt.Sprintf("备份来自更新版本的 BoLog（数据版本 v%d，当前版本支持到 v%d），请升级后再导入", int(sv), schemaVersion)}
		}
		switch {
		case sv == 1:
			migrateV1Raw(d, now.UnixMilli())
			migrateV2Raw(d, now.UnixMilli())
			migrateV3Raw(d)
			migrateV4Raw(d)
			purgeExpiredRaw(d, now.UnixMilli())
			d["schemaVersion"] = float64(schemaVersion)
		case sv == 2:
			migrateV2Raw(d, now.UnixMilli())
			migrateV3Raw(d)
			migrateV4Raw(d)
			purgeExpiredRaw(d, now.UnixMilli())
			d["schemaVersion"] = float64(schemaVersion)
		case sv == 3:
			migrateV3Raw(d)
			migrateV4Raw(d)
			purgeExpiredRaw(d, now.UnixMilli())
			d["schemaVersion"] = float64(schemaVersion)
		case sv == 4:
			migrateV4Raw(d)
			purgeExpiredRaw(d, now.UnixMilli())
			d["schemaVersion"] = float64(schemaVersion)
		case sv == float64(schemaVersion):
			normalizeV5Raw(d)
			purgeExpiredRaw(d, now.UnixMilli())
		}
	}
	normalizeV5Raw(d)
	normalizeLedgerNameRaw(d)
	if err := validateState(d, "", now); err != nil {
		return map[string]any{"ok": false, "error": "备份数据校验失败：" + err.Error()}
	}
	exportedAt := ""
	if s, ok := m["exportedAt"].(string); ok {
		exportedAt = s
	}
	return map[string]any{"ok": true, "data": normalizeState(d), "exportedAt": exportedAt}
}

func (s *Storage) readBackupFile(filePath string) map[string]any {
	st, err := os.Stat(filePath)
	if err != nil {
		return map[string]any{"ok": false, "error": "读取备份文件失败：" + err.Error()}
	}
	if !st.Mode().IsRegular() {
		return map[string]any{"ok": false, "error": "选择的不是文件"}
	}
	if st.Size() > maxBackupBytes {
		return map[string]any{"ok": false, "error": "备份文件超过 20 MB，无法导入"}
	}
	b, err := os.ReadFile(filePath)
	if err != nil {
		return map[string]any{"ok": false, "error": "读取备份文件失败：" + err.Error()}
	}
	parsed := parseBackup(string(b))
	if ok, _ := parsed["ok"].(bool); !ok {
		return parsed
	}
	body := parsed["data"].(stateBody)
	exportedAt, _ := parsed["exportedAt"].(string)
	return map[string]any{
		"ok":   true,
		"data": body,
		"preview": map[string]any{
			"items":         len(body.Items),
			"logs":          len(body.Logs),
			"categories":    len(body.Categories),
			"anniversaries": len(body.Anniversaries),
			"recurring":     len(body.Recurring),
			"reminders":     len(body.Reminders),
			"exportedAt":    exportedAt,
		},
	}
}
