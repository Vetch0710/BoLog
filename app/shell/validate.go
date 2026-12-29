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
	schemaVersion  = 4
	backupFormat   = "bolog-backup"
	backupVersion  = 1
	maxBackupBytes = 20 * 1024 * 1024
	ledgerName     = "账本"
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
	if len(errors) > 0 {
		return fmt.Errorf("%s", strings.Join(errors, "；"))
	}
	items, categories, logs, anniversaries := itemsRaw, catsRaw, logsRaw, annsRaw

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
				err(at + "的账本名称必须为「" + ledgerName + "」")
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
