package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

/**
 * 数据校验（与旧版 Electron 外壳的 storage.js 逐条对齐）
 * 输入是 JSON 解析后的值：对象 = map[string]any，数组 = []any，数字 = float64。
 * 只有校验通过的数据才会写到磁盘。
 */

const (
	dataFormat     = "bolog-data"
	schemaVersion  = 5
	backupFormat   = "bolog-backup"
	backupVersion  = 1
	maxBackupBytes = 20 * 1024 * 1024
	ledgerName     = "账单"
	deleteTTLMs    = int64(30) * 24 * 60 * 60 * 1000
)

var itemTypes = []string{"check", "number", "money"}
var kinds = []string{"expense", "income"}

var defaultExpense = []string{"餐饮", "交通", "购物", "日用", "娱乐", "医疗", "居住", "学习", "人情", "其他"}
var defaultIncome = []string{"工资", "奖金", "兼职", "理财", "红包", "其他"}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

/** 本地日历日 YYYY-MM-DD（不用 UTC，避免时区偏移） */
func localDateStr(d time.Time) string {
	return fmt.Sprintf("%04d-%s-%s", d.Year(), pad2(int(d.Month())), pad2(d.Day()))
}

func todayLocal() string { return localDateStr(time.Now()) }

func isValidDateStr(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < 10; i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	y, _ := strconv.Atoi(s[0:4])
	m, _ := strconv.Atoi(s[5:7])
	d, _ := strconv.Atoi(s[8:10])
	// 与 JS `new Date(y, m-1, d)` 行为对齐：0-99 年被映射到 1900+ 年，因此校验失败
	if y < 100 {
		return false
	}
	dt := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return dt.Year() == y && int(dt.Month()) == m && dt.Day() == d
}

/** 24 小时制时间 HH:mm（00:00–23:59） */
func isValidTimeHHMM(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	for i := 0; i < 5; i++ {
		if i == 2 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	h, _ := strconv.Atoi(s[0:2])
	m, _ := strconv.Atoi(s[3:5])
	return h >= 0 && h <= 23 && m >= 0 && m <= 59
}

/** 可选时间字段：存在时必须是 24 小时制 HH:mm（00:00–23:59） */
func isOptionalHHMMField(m map[string]any, key string) bool {
	v, exists := m[key]
	if !exists {
		return true
	}
	s, ok := v.(string)
	return ok && isValidTimeHHMM(s)
}

/** 整数范围校验（JSON 数字为 float64，要求无小数） */
func isIntBetween(v any, lo, hi float64) bool {
	f, ok := isFiniteNumber(v)
	return ok && f >= lo && f <= hi && math.Trunc(f) == f
}

func isRemindBeforeDays(v any) bool {
	f, ok := isFiniteNumber(v)
	return ok && f >= 0 && f <= 365 && math.Trunc(f) == f
}

func isOptionalDateField(m map[string]any, key string) bool {
	v, exists := m[key]
	if !exists {
		return true
	}
	s, ok := v.(string)
	return ok && (s == "" || isValidDateStr(s))
}

func isCycle(v any) bool {
	s, ok := v.(string)
	return ok && (s == "monthly" || s == "yearly")
}

func asObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

/** 按字符数计长度（中文、emoji 都按 1 个字） */
func charLen(s string) int { return utf8.RuneCountInString(s) }

func isFiniteNumber(v any) (float64, bool) {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func isTimestamp(v any) bool {
	f, ok := isFiniteNumber(v)
	return ok && f >= 0
}

func isKind(v any) bool {
	s, ok := v.(string)
	return ok && (s == "expense" || s == "income")
}

func isItemType(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, t := range itemTypes {
		if s == t {
			return true
		}
	}
	return false
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

func isBool(v any) bool {
	_, ok := v.(bool)
	return ok
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

/**
 * 校验一份数据结构（磁盘 data.json 或备份 data 部分）。
 * 成功返回 nil；失败返回错误（多条用；拼接，最多 20 条）。
 */
func validateState(data any, today string, now time.Time) error {
	if today == "" {
		today = localDateStr(now)
	}
	var errors []string
	err := func(m string) {
		if len(errors) < 20 {
			errors = append(errors, m)
		}
	}

	obj, ok := asObject(data)
	if !ok {
		return fmt.Errorf("数据不是对象")
	}
	if v, ok := obj["schemaVersion"]; !ok || toNumber(v) != float64(schemaVersion) {
		err(fmt.Sprintf("schemaVersion 不受支持（需要 %d）", schemaVersion))
	}
	itemsRaw, itemsIsArr := obj["items"].([]any)
	catsRaw, catsIsArr := obj["categories"].([]any)
	logsRaw, logsIsArr := obj["logs"].([]any)
	annsRaw, annsIsArr := obj["anniversaries"].([]any)
	recRaw, recIsArr := obj["recurring"].([]any)
	remRaw, remIsArr := obj["reminders"].([]any)
	if !itemsIsArr {
		err("items 必须是数组")
	}
	if !catsIsArr {
		err("categories 必须是数组")
	}
	if !logsIsArr {
		err("logs 必须是数组")
	}
	if !annsIsArr {
		err("anniversaries 必须是数组")
	}
	if !recIsArr {
		err("recurring 必须是数组")
	}
	if !remIsArr {
		err("reminders 必须是数组")
	}
	if len(errors) > 0 {
		return fmt.Errorf("%s", strings.Join(errors, "；"))
	}
	items, categories, logs, anniversaries, recurring, reminders := itemsRaw, catsRaw, logsRaw, annsRaw, recRaw, remRaw

	/* ---- categories ---- */
	if len(categories) > 1000 {
		err("分类数量超出上限（1000）")
	}
	catByID := map[string]map[string]any{}
	catNameKey := map[string]bool{}
	for i, raw := range categories {
		at := fmt.Sprintf("分类[%d]", i)
		c, ok := asObject(raw)
		if !ok {
			err(at + "格式错误")
			continue
		}
		if id, ok := c["id"].(string); !ok || id == "" {
			err(at + "缺少 id")
		} else if catByID[id] != nil {
			err(at + "的 id 重复")
		} else {
			catByID[id] = c
		}
		if name, ok := c["name"].(string); !ok {
			err(at + "缺少名称")
		} else {
			n := strings.TrimSpace(name)
			if n == "" {
				err(at + "名称为空")
			} else if charLen(n) > 6 {
				err(fmt.Sprintf("%s「%s」名称超过 6 个字", at, n))
			}
			if n != name {
				err(at + "名称含首尾空格")
			}
		}
		if !isKind(c["kind"]) {
			err(at + "的 kind 无效")
		}
		if !isBool(c["hidden"]) {
			err(at + "的 hidden 必须是布尔值")
		}
		if !isBool(c["builtin"]) {
			err(at + "的 builtin 必须是布尔值")
		}
		if !isTimestamp(c["createdAt"]) {
			err(at + "的 createdAt 无效")
		}
		if kindStr, okKind := c["kind"].(string); okKind {
			if nameStr, okName := c["name"].(string); okName {
				key := kindStr + "|" + nameStr
				if catNameKey[key] {
					dir := "收入"
					if kindStr == "expense" {
						dir = "支出"
					}
					err(fmt.Sprintf("分类「%s」在%s里重复", nameStr, dir))
				}
				catNameKey[key] = true
			}
		}
	}
	for _, kind := range kinds {
		hasVisible := false
		for _, raw := range categories {
			c, ok := asObject(raw)
			if !ok {
				continue
			}
			if ks, _ := c["kind"].(string); ks != kind {
				continue
			}
			if h, ok := c["hidden"].(bool); ok && !h {
				hasVisible = true
				break
			}
		}
		if !hasVisible {
			if kind == "expense" {
				err("支出分类至少要有 1 个未隐藏的")
			} else {
				err("收入分类至少要有 1 个未隐藏的")
			}
		}
	}

	/* ---- items ---- */
	if len(items) > 1000 {
		err("事项数量超出上限（1000）")
	}
	itemByID := map[string]map[string]any{}
	nameSeen := map[string]bool{}
	moneyCount := 0
	for i, raw := range items {
		at := fmt.Sprintf("事项[%d]", i)
		it, ok := asObject(raw)
		if !ok {
			err(at + "格式错误")
			continue
		}
		if id, ok := it["id"].(string); !ok || id == "" {
			err(at + "缺少 id")
		} else if itemByID[id] != nil {
			err(at + "的 id 重复")
		} else {
			itemByID[id] = it
		}
		nameStr := ""
		typeStr, _ := it["type"].(string)
		if name, ok := it["name"].(string); !ok {
			err(at + "缺少名称")
		} else {
			nameStr = name
			n := strings.TrimSpace(name)
			if n == "" {
				err(at + "名称为空")
			} else if charLen(n) > 16 {
				err(fmt.Sprintf("%s「%s」名称超过 16 个字", at, n))
			}
			if n != name {
				err(at + "名称含首尾空格")
			}
			if n != "" {
				// 名称按类型隔离：同类型内唯一；不同类型允许同名（如打卡「锻炼」+ 记数「锻炼」）
				key := typeStr + "\x00" + n
				if nameSeen[key] {
					err(fmt.Sprintf("同类型事项名称重复：「%s」", n))
				} else {
					nameSeen[key] = true
				}
			}
		}
		if !isItemType(it["type"]) {
			err(at + "的 type 无效")
		} else if typeStr == "money" {
			moneyCount++
			if nameStr != ledgerName {
				err(at + "的账单名称必须为「" + ledgerName + "」")
			}
		}
		if hasKey(it, "deletedAt") {
			if d, ok := isFiniteNumber(it["deletedAt"]); !ok || d < 0 {
				err(at + "的 deletedAt 无效")
			}
		}
		if unit, ok := it["unit"].(string); !ok {
			err(at + "的 unit 必须是文本")
		} else {
			if charLen(unit) > 4 {
				err(at + "的单位超过 4 个字")
			}
			if ts, _ := it["type"].(string); ts != "number" && unit != "" {
				err(at + "只有记数事项可以设置单位")
			}
		}
		if act, ok := it["active"].(bool); !ok {
			err(at + "的 active 必须是布尔值")
		} else if d, hasDel := it["deletedAt"]; hasDel {
			if _, ok := isFiniteNumber(d); ok && act {
				err(at + "已删除（deletedAt）时 active 必须为 false")
			}
		}
		if !isTimestamp(it["createdAt"]) {
			err(at + "的 createdAt 无效")
		}
		if !isTimestamp(it["updatedAt"]) {
			err(at + "的 updatedAt 无效")
		}
		if hasKey(it, "order") {
			if v, ok := isFiniteNumber(it["order"]); !ok || v < 0 {
				err(at + "的 order 无效")
			}
		}
		if hasKey(it, "remindTime") {
			rt, ok := it["remindTime"].(string)
			if !ok {
				err(at + "的 remindTime 必须是文本")
			} else if rt != "" {
				if !isValidTimeHHMM(rt) {
					err(at + "的 remindTime 需为 HH:mm")
				}
				if typeStr == "money" {
					err(at + "只有打卡 / 记数事项可以设置每日提醒")
				}
			}
		}
		if !isOptionalDateField(it, "remindLastDate") {
			err(at + "的 remindLastDate 无效（需 YYYY-MM-DD）")
		}
	}

	if moneyCount > 1 {
		err("只能有一个记账事项")
	}

	/* ---- logs ---- */
	if len(logs) > 300000 {
		err("记录数量超出上限（300000）")
	}
	logIDs := map[string]bool{}
	dailyKey := map[string]bool{}
	for i, raw := range logs {
		at := fmt.Sprintf("记录[%d]", i)
		l, ok := asObject(raw)
		if !ok {
			err(at + "格式错误")
			continue
		}
		if id, ok := l["id"].(string); !ok || id == "" {
			err(at + "缺少 id")
		} else if logIDs[id] {
			err(at + "的 id 重复")
		} else {
			logIDs[id] = true
		}

		itemID, _ := l["itemId"].(string)
		it := itemByID[itemID]
		if it == nil {
			err(at + "引用了不存在的事项")
		}
		date, _ := l["date"].(string)
		if !isValidDateStr(date) {
			err(at + "日期无效（需 YYYY-MM-DD）")
		} else if date > today {
			err(fmt.Sprintf("%s日期 %s 晚于今天", at, date))
		}
		if !isTimestamp(l["createdAt"]) {
			err(at + "的 createdAt 无效")
		}
		if !isTimestamp(l["updatedAt"]) {
			err(at + "的 updatedAt 无效")
		}
		if note, ok := l["note"].(string); !ok {
			err(at + "的 note 必须是文本")
		} else if charLen(note) > 30 {
			err(at + "的备注超过 30 个字")
		}
		if v, exists := l["recurringId"]; exists {
			if rid, ok := v.(string); !ok || rid == "" {
				err(at + "的 recurringId 无效")
			}
		}

		if it == nil {
			continue
		}

		itType, _ := it["type"].(string)
		daily := itemID != "" && date != ""
		dkey := itemID + "|" + date
		switch itType {
		case "check":
			if v, ok := isFiniteNumber(l["value"]); !ok || v != 1 {
				err(at + "打卡记录的 value 必须为 1")
			}
			if hasKey(l, "kind") || hasKey(l, "categoryId") || hasKey(l, "amount") {
				err(at + "打卡记录不应包含金额字段")
			}
			if daily {
				if dailyKey[dkey] {
					itemName, _ := it["name"].(string)
					err(fmt.Sprintf("事项「%s」在 %s 有多条打卡记录", itemName, date))
				}
				dailyKey[dkey] = true
			}
		case "number":
			if v, ok := isFiniteNumber(l["value"]); !ok {
				err(at + "记数记录的 value 必须是数字")
			} else if math.Abs(v) > 1e12 {
				err(at + "数值超出范围")
			}
			if hasKey(l, "kind") || hasKey(l, "categoryId") || hasKey(l, "amount") {
				err(at + "记数记录不应包含金额字段")
			}
			if daily {
				if dailyKey[dkey] {
					itemName, _ := it["name"].(string)
					err(fmt.Sprintf("事项「%s」在 %s 有多条记数记录", itemName, date))
				}
				dailyKey[dkey] = true
			}
		case "money":
			if !isKind(l["kind"]) {
				err(at + "的收支类型无效")
			}
			if amt, ok := isFiniteNumber(l["amount"]); !ok || amt <= 0 {
				err(at + "金额必须大于 0")
			} else {
				if amt > 1e9 {
					err(at + "金额超出范围")
				}
				if math.Abs(amt*100-math.Round(amt*100)) > 1e-6 {
					err(at + "金额最多两位小数")
				}
			}
			catID, _ := l["categoryId"].(string)
			c := catByID[catID]
			if c == nil {
				err(at + "引用了不存在的分类")
			} else if c["kind"] != l["kind"] {
				// 与 JS `c.kind !== l.kind` 对齐（interface 相等比较）
				err(at + "的分类与收支方向不一致")
			}
			if hasKey(l, "value") {
				err(at + "记账记录不应包含 value")
			}
		}
	}

	/* ---- anniversaries ---- */
	if len(anniversaries) > 1000 {
		err("纪念日数量超出上限（1000）")
	}
	annIDs := map[string]bool{}
	for i, raw := range anniversaries {
		at := fmt.Sprintf("纪念日[%d]", i)
		a, ok := asObject(raw)
		if !ok {
			err(at + "格式错误")
			continue
		}
		if id, ok := a["id"].(string); !ok || id == "" {
			err(at + "缺少 id")
		} else if annIDs[id] {
			err(at + "的 id 重复")
		} else {
			annIDs[id] = true
		}
		if name, ok := a["name"].(string); !ok {
			err(at + "缺少名称")
		} else {
			n := strings.TrimSpace(name)
			if n == "" {
				err(at + "名称为空")
			} else if charLen(n) > 16 {
				err(fmt.Sprintf("%s「%s」名称超过 16 个字", at, n))
			}
			if n != name {
				err(at + "名称含首尾空格")
			}
		}
		if date, ok := a["date"].(string); !ok {
			err(at + "缺少日期")
		} else if !isValidDateStr(date) {
			err(at + "日期无效（需 YYYY-MM-DD）")
		}
		if !isTimestamp(a["createdAt"]) {
			err(at + "的 createdAt 无效")
		}
		if !isTimestamp(a["updatedAt"]) {
			err(at + "的 updatedAt 无效")
		}
	}

	/* ---- recurring（周期账单）---- */
	if len(recurring) > 1000 {
		err("周期账单数量超出上限（1000）")
	}
	recIDs := map[string]bool{}
	for i, raw := range recurring {
		at := fmt.Sprintf("周期账单[%d]", i)
		r, ok := asObject(raw)
		if !ok {
			err(at + "格式错误")
			continue
		}
		if id, ok := r["id"].(string); !ok || id == "" {
			err(at + "缺少 id")
		} else if recIDs[id] {
			err(at + "的 id 重复")
		} else {
			recIDs[id] = true
		}
		if name, ok := r["name"].(string); !ok {
			err(at + "缺少名称")
		} else {
			n := strings.TrimSpace(name)
			if n == "" {
				err(at + "名称为空")
			} else if charLen(n) > 16 {
				err(fmt.Sprintf("%s「%s」名称超过 16 个字", at, n))
			}
			if n != name {
				err(at + "名称含首尾空格")
			}
		}
		if !isKind(r["kind"]) {
			err(at + "的 kind 无效")
		}
		if amt, ok := isFiniteNumber(r["amount"]); !ok || amt <= 0 {
			err(at + "金额必须大于 0")
		} else {
			if amt > 1e9 {
				err(at + "金额超出范围")
			}
			if math.Abs(amt*100-math.Round(amt*100)) > 1e-6 {
				err(at + "金额最多两位小数")
			}
		}
		catID, _ := r["categoryId"].(string)
		c := catByID[catID]
		if c == nil {
			err(at + "引用了不存在的分类")
		} else if kindStr, ok := r["kind"].(string); ok && c["kind"] != kindStr {
			err(at + "的分类与收支方向不一致")
		}
		cyc, _ := r["cycle"].(string)
		if !isCycle(r["cycle"]) {
			err(at + "的 cycle 无效（monthly / yearly）")
		}
		if v, ok := r["day"]; !ok {
			err(at + "缺少 day")
		} else if !isIntBetween(v, 1, 31) {
			err(at + "的 day 无效（需 1–31 的整数）")
		}
		if cyc == "yearly" {
			if v, ok := r["month"]; !ok {
				err(at + "缺少 month")
			} else if !isIntBetween(v, 1, 12) {
				err(at + "的 month 无效（需 1–12 的整数）")
			}
		}
		if nd, ok := r["nextDate"].(string); !ok {
			err(at + "缺少下次日期")
		} else if !isValidDateStr(nd) {
			err(at + "的 nextDate 无效（需 YYYY-MM-DD）")
		}
		if v, exists := r["remindBeforeDays"]; exists && v != nil {
			if !isRemindBeforeDays(v) {
				err(at + "的 remindBeforeDays 需为 0–365 的整数")
			}
		}
		if v, exists := r["note"]; exists {
			if s, ok := v.(string); !ok {
				err(at + "的 note 必须是文本")
			} else if charLen(s) > 30 {
				err(at + "的备注超过 30 个字")
			}
		}
		if _, ok := r["enabled"].(bool); !ok {
			err(at + "的 enabled 必须是布尔值")
		}
		if !isTimestamp(r["createdAt"]) {
			err(at + "的 createdAt 无效")
		}
		if !isTimestamp(r["updatedAt"]) {
			err(at + "的 updatedAt 无效")
		}
		if !isOptionalDateField(r, "lastNotifiedDate") {
			err(at + "的 lastNotifiedDate 无效（需 YYYY-MM-DD）")
		}
	}

	/* ---- reminders（事件提醒）---- */
	if len(reminders) > 1000 {
		err("事件提醒数量超出上限（1000）")
	}
	remIDs := map[string]bool{}
	for i, raw := range reminders {
		at := fmt.Sprintf("提醒[%d]", i)
		r, ok := asObject(raw)
		if !ok {
			err(at + "格式错误")
			continue
		}
		if id, ok := r["id"].(string); !ok || id == "" {
			err(at + "缺少 id")
		} else if remIDs[id] {
			err(at + "的 id 重复")
		} else {
			remIDs[id] = true
		}
		if title, ok := r["title"].(string); !ok {
			err(at + "缺少标题")
		} else {
			n := strings.TrimSpace(title)
			if n == "" {
				err(at + "标题为空")
			} else if charLen(n) > 30 {
				err(at + "的标题超过 30 个字")
			}
			if n != title {
				err(at + "标题含首尾空格")
			}
		}
		if date, ok := r["date"].(string); !ok {
			err(at + "缺少日期")
		} else if !isValidDateStr(date) {
			err(at + "的 date 无效（需 YYYY-MM-DD）")
		}
		if v, exists := r["remindBeforeDays"]; exists && v != nil {
			if !isRemindBeforeDays(v) {
				err(at + "的 remindBeforeDays 需为 0–365 的整数")
			}
		}
		if v, exists := r["note"]; exists {
			if s, ok := v.(string); !ok {
				err(at + "的 note 必须是文本")
			} else if charLen(s) > 30 {
				err(at + "的备注超过 30 个字")
			}
		}
		done, okDone := r["done"].(bool)
		if !okDone {
			err(at + "的 done 必须是布尔值")
		}
		if v, exists := r["doneAt"]; exists && v != nil {
			if !isTimestamp(v) {
				err(at + "的 doneAt 无效")
			}
		} else if done {
			err(at + "已完成但缺少 doneAt")
		}
		if !isTimestamp(r["createdAt"]) {
			err(at + "的 createdAt 无效")
		}
		if !isTimestamp(r["updatedAt"]) {
			err(at + "的 updatedAt 无效")
		}
		if !isOptionalDateField(r, "lastNotifiedDate") {
			err(at + "的 lastNotifiedDate 无效（需 YYYY-MM-DD）")
		}
		if !isOptionalHHMMField(r, "time") {
			err(at + "的 time 无效（需 HH:mm）")
		}
		if v, exists := r["repeat"]; exists && v != nil {
			if s, ok := v.(string); !ok || s != "none" {
				err(at + "的 repeat 首版仅支持 none")
			}
		}
	}

	if len(errors) > 0 {
		return fmt.Errorf("%s", strings.Join(errors, "；"))
	}
	return nil
}

/** JSON 数字都解析成 float64；schemaVersion 允许写成 1 或 1.0 */
func toNumber(v any) float64 {
	if f, ok := isFiniteNumber(v); ok {
		return f
	}
	return math.NaN()
}
