package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestV4ToV5MigrationAddsRecurringAndReminders(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	legacy := createInitialState(nowMs())
	legacy.SchemaVersion = 4
	legacy.Recurring = nil
	legacy.Reminders = nil
	addItem(&legacy, map[string]any{"name": "锻炼", "type": "check"})
	// 模拟 v4 文件：只有 4 个顶层数组
	doc := map[string]any{
		"format": dataFormat, "schemaVersion": 4,
		"items": legacy.Items, "categories": legacy.Categories, "logs": legacy.Logs, "anniversaries": legacy.Anniversaries,
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(st.dataFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	if got.SchemaVersion != schemaVersion || len(got.Recurring) != 0 || len(got.Reminders) != 0 {
		t.Fatalf("v4 迁移应补空 recurring / reminders：sv=%d rec=%d rem=%d", got.SchemaVersion, len(got.Recurring), len(got.Reminders))
	}
	if len(got.Items) != 1 || got.Items[0].(map[string]any)["name"] != "锻炼" {
		t.Fatalf("迁移不应丢失原有事项：%v", got.Items)
	}
	var disk dataDoc
	b, _ := os.ReadFile(st.dataFile)
	if err := json.Unmarshal(b, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.SchemaVersion != schemaVersion || disk.Recurring == nil || disk.Reminders == nil {
		t.Fatalf("写回磁盘应升到 v%d 且带两个新数组：sv=%d", schemaVersion, disk.SchemaVersion)
	}

	// 旧 v4 备份自动迁移后导入（data 里确实没有 recurring / reminders 字段）
	v4body := createInitialState(nowMs())
	v4body.SchemaVersion = 4
	v4body.Recurring = []any{}
	v4body.Reminders = []any{}
	bak := map[string]any{
		"format": backupFormat, "version": backupVersion, "exportedAt": "2026-12-28T00:00:00.000Z",
		"data": map[string]any{
			"schemaVersion": 4, "items": []any{}, "categories": v4body.Categories, "logs": []any{}, "anniversaries": []any{},
		},
	}
	braw, _ := json.Marshal(bak)
	parsed := parseBackup(string(braw))
	if !okOf(parsed) {
		t.Fatalf("v4 旧备份应可迁移导入：%s", errOf(parsed))
	}
	pb := parsed["data"].(stateBody)
	if len(pb.Recurring) != 0 || len(pb.Reminders) != 0 || pb.SchemaVersion != schemaVersion {
		t.Fatalf("v4 备份迁移后应带空数组：sv=%d rec=%d rem=%d", pb.SchemaVersion, len(pb.Recurring), len(pb.Reminders))
	}
}

func TestV5RecurringAndReminderValidation(t *testing.T) {
	now := float64(nowMs())
	body := createInitialState(nowMs())
	expCat := catID(t, body, "expense", "餐饮")
	incCat := catID(t, body, "income", "其他")
	body.Recurring = append(body.Recurring, map[string]any{
		"id": uuidV4(), "name": "物业费", "kind": "expense", "amount": 260.5,
		"categoryId": expCat, "cycle": "monthly", "day": 15.0, "nextDate": "2027-01-15",
		"remindBeforeDays": 5.0, "note": "每月 15 号交", "enabled": true,
		"createdAt": now, "updatedAt": now, "lastNotifiedDate": "2026-12-30",
	})
	body.Recurring = append(body.Recurring, map[string]any{
		"id": uuidV4(), "name": "年费会员", "kind": "expense", "amount": 199.0,
		"categoryId": expCat, "cycle": "yearly", "month": 12.0, "day": 30.0, "nextDate": "2026-12-30",
		"enabled": true, "createdAt": now, "updatedAt": now,
	})
	body.Reminders = append(body.Reminders, map[string]any{
		"id": uuidV4(), "title": "交房租", "date": "2027-01-01", "time": "15:30",
		"remindBeforeDays": 3.0, "note": "转账给房东", "done": false,
		"repeat": "none", "createdAt": now, "updatedAt": now,
	})
	body.Reminders = append(body.Reminders, map[string]any{
		"id": uuidV4(), "title": "还信用卡", "date": "2026-12-20",
		"done": true, "doneAt": now, "lastNotifiedDate": "2026-12-19",
		"createdAt": now, "updatedAt": now,
	})
	if err := validateState(body.toAny(), "", time.Now()); err != nil {
		t.Fatalf("合法的周期账单 / 事件提醒被拒绝：%v", err)
	}

	mustErr := func(mut func(s *stateBody), part string) {
		t.Helper()
		s := cloneState(t, body)
		mut(&s)
		err := validateState(s.toAny(), "", time.Now())
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("应报 %q，实际 %v", part, err)
		}
	}

	// ---- 周期账单 ----
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["name"] = "" }, "名称为空")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["name"] = " 物业费" }, "首尾空格")
	mustErr(func(s *stateBody) {
		s.Recurring[0].(map[string]any)["name"] = "一二三四五六七八九十一二三四五六七"
	}, "超过 16 个字")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["amount"] = 0.0 }, "金额必须大于 0")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["amount"] = 1.234 }, "两位小数")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["categoryId"] = incCat }, "收支方向不一致")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["categoryId"] = "no-such-cat" }, "不存在的分类")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["cycle"] = "weekly" }, "cycle 无效")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["cycle"] = "quarterly" }, "cycle 无效")
	mustErr(func(s *stateBody) { delete(s.Recurring[0].(map[string]any), "day") }, "缺少 day")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["day"] = 0.0 }, "day 无效")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["day"] = 32.0 }, "day 无效")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["day"] = 1.5 }, "day 无效")
	mustErr(func(s *stateBody) { delete(s.Recurring[1].(map[string]any), "month") }, "缺少 month")
	mustErr(func(s *stateBody) { s.Recurring[1].(map[string]any)["month"] = 0.0 }, "month 无效")
	mustErr(func(s *stateBody) { s.Recurring[1].(map[string]any)["month"] = 13.0 }, "month 无效")
	mustErr(func(s *stateBody) { s.Recurring[1].(map[string]any)["month"] = 6.5 }, "month 无效")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["nextDate"] = "2027-02-30" }, "nextDate 无效")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["remindBeforeDays"] = 366.0 }, "0–365 的整数")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["remindBeforeDays"] = 1.5 }, "0–365 的整数")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["remindBeforeDays"] = -1.0 }, "0–365 的整数")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["note"] = strings.Repeat("字", 31) }, "备注超过 30 个字")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["enabled"] = "yes" }, "enabled 必须是布尔值")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["lastNotifiedDate"] = "2026/12/30" }, "lastNotifiedDate 无效")
	mustErr(func(s *stateBody) { s.Recurring[0].(map[string]any)["id"] = "" }, "缺少 id")

	// 省略可选字段也应合法
	noOpt := cloneState(t, body)
	r0 := noOpt.Recurring[0].(map[string]any)
	delete(r0, "remindBeforeDays")
	delete(r0, "note")
	delete(r0, "lastNotifiedDate")
	if err := validateState(noOpt.toAny(), "", time.Now()); err != nil {
		t.Fatalf("周期账单缺少可选字段应合法：%v", err)
	}

	// ---- 事件提醒 ----
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["title"] = "" }, "标题为空")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["title"] = "交房租 " }, "首尾空格")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["title"] = strings.Repeat("字", 31) }, "超过 30 个字")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["date"] = "2027-13-01" }, "date 无效")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["remindBeforeDays"] = 400.0 }, "0–365 的整数")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["done"] = true }, "缺少 doneAt")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["doneAt"] = "bad" }, "doneAt 无效")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["repeat"] = "weekly" }, "仅支持 none")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["note"] = strings.Repeat("字", 31) }, "备注超过 30 个字")
	mustErr(func(s *stateBody) { s.Reminders[1].(map[string]any)["lastNotifiedDate"] = "bad" }, "lastNotifiedDate 无效")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["time"] = "24:00" }, "time 无效（需 HH:mm）")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["time"] = "9:30" }, "time 无效（需 HH:mm）")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["time"] = "09:30:15" }, "time 无效（需 HH:mm）")
	mustErr(func(s *stateBody) { s.Reminders[0].(map[string]any)["time"] = true }, "time 无效（需 HH:mm）")

	// ---- 每日时间点提醒（挂在事项上）----
	okBody := cloneState(t, body)
	addItem(&okBody, map[string]any{"name": "锻炼", "type": "check", "remindTime": "21:30", "remindLastDate": "2026-12-30"})
	addItem(&okBody, map[string]any{"name": "体重", "type": "number", "unit": "kg", "remindTime": "07:05"})
	if err := validateState(okBody.toAny(), "", time.Now()); err != nil {
		t.Fatalf("合法的每日提醒事项被拒绝：%v", err)
	}
	badDaily := func(over map[string]any, part string) {
		t.Helper()
		s := cloneState(t, body)
		addItem(&s, over)
		err := validateState(s.toAny(), "", time.Now())
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("每日提醒 %v 应报 %q，实际 %v", over, part, err)
		}
	}
	badDaily(map[string]any{"name": "锻炼", "type": "check", "remindTime": "24:00"}, "remindTime 需为 HH:mm")
	badDaily(map[string]any{"name": "锻炼", "type": "check", "remindTime": "9:00"}, "remindTime 需为 HH:mm")
	badDaily(map[string]any{"name": "锻炼", "type": "check", "remindTime": 2130.0}, "remindTime 必须是文本")
	badDaily(map[string]any{"name": "锻炼", "type": "check", "remindLastDate": "2026/12/30"}, "remindLastDate 无效")
	badDaily(map[string]any{"name": "账单", "type": "money", "remindTime": "20:00"}, "只有打卡 / 记数事项可以设置每日提醒")
	// 空字符串视为不提醒，应合法
	emptyRem := cloneState(t, body)
	addItem(&emptyRem, map[string]any{"name": "锻炼", "type": "check", "remindTime": ""})
	if err := validateState(emptyRem.toAny(), "", time.Now()); err != nil {
		t.Fatalf("remindTime 为空应视为关闭提醒：%v", err)
	}

	// 周期账单续费流水：log 可带 recurringId 关联；空串/非文本拒绝
	withLog := cloneState(t, body)
	ledger := addItem(&withLog, map[string]any{"name": "账单", "type": "money"})
	addLog(&withLog, map[string]any{"itemId": ledger["id"], "date": todayLocal(), "kind": "expense", "categoryId": expCat, "amount": 25.0, "recurringId": "rec-1"})
	if err := validateState(withLog.toAny(), "", time.Now()); err != nil {
		t.Fatalf("带 recurringId 的记账流水应合法：%v", err)
	}
	badRid := cloneState(t, withLog)
	badRid.Logs[len(badRid.Logs)-1].(map[string]any)["recurringId"] = ""
	if err := validateState(badRid.toAny(), "", time.Now()); err == nil || !strings.Contains(err.Error(), "recurringId 无效") {
		t.Fatalf("空 recurringId 应报错，实际 %v", err)
	}
	badRid2 := cloneState(t, withLog)
	badRid2.Logs[len(badRid2.Logs)-1].(map[string]any)["recurringId"] = 123.0
	if err := validateState(badRid2.toAny(), "", time.Now()); err == nil || !strings.Contains(err.Error(), "recurringId 无效") {
		t.Fatalf("非文本 recurringId 应报错，实际 %v", err)
	}
}

func TestReminderBackupPreviewAndPrefs(t *testing.T) {
	now := float64(nowMs())
	body := createInitialState(nowMs())
	expCat := catID(t, body, "expense", "餐饮")
	body.Recurring = append(body.Recurring, map[string]any{
		"id": uuidV4(), "name": "视频会员", "kind": "expense", "amount": 25.0,
		"categoryId": expCat, "cycle": "monthly", "day": 8.0, "nextDate": "2027-01-08",
		"note": "", "enabled": true, "createdAt": now, "updatedAt": now,
	})
	body.Reminders = append(body.Reminders, map[string]any{
		"id": uuidV4(), "title": "体检", "date": "2027-01-10",
		"note": "", "done": false, "repeat": "none", "createdAt": now, "updatedAt": now,
	})
	body.Reminders = append(body.Reminders, map[string]any{
		"id": uuidV4(), "title": "续签合同", "date": "2026-12-29",
		"note": "", "done": true, "doneAt": now, "createdAt": now, "updatedAt": now,
	})

	dir := t.TempDir()
	st := newStorage(dir)
	path := filepath.Join(dir, "b.json")
	if res := st.exportBackup(body.toAny(), path); !okOf(res) {
		t.Fatal(errOf(res))
	}
	read := st.readBackupFile(path)
	if !okOf(read) {
		t.Fatal(errOf(read))
	}
	preview := read["preview"].(map[string]any)
	if preview["recurring"] != 1 || preview["reminders"] != 2 {
		t.Fatalf("备份预览应统计周期账单与提醒：%v", preview)
	}
	rb := read["data"].(stateBody)
	if len(rb.Recurring) != 1 || rb.Recurring[0].(map[string]any)["name"] != "视频会员" {
		t.Fatalf("备份应保留周期账单：%v", rb.Recurring)
	}
	if len(rb.Reminders) != 2 || rb.Reminders[1].(map[string]any)["title"] != "续签合同" {
		t.Fatalf("备份应保留事件提醒：%v", rb.Reminders)
	}

	// 偏好：提醒默认值
	pdir := t.TempDir()
	ps := newPrefsStore(pdir)
	p := ps.load()
	if remindBillDays(p) != defaultBillRemindDays || remindEventDays(p) != defaultEventRemindDays || p.RemindPopupDisabled || p.RemindItemDisabled || p.RemindBillDisabled {
		t.Fatalf("提醒默认偏好不对：bill=%d event=%d popupOff=%v", remindBillDays(p), remindEventDays(p), p.RemindPopupDisabled)
	}
	res := savePrefsPatch(ps, map[string]any{"remind": map[string]any{"billDays": 3.0, "eventDays": 0.0, "popupDisabled": true}}, true)
	if !okOf(res) {
		t.Fatalf("合法提醒设置应成功：%v", res)
	}
	prefsMap := res["prefs"].(map[string]any)
	rm := prefsMap["remind"].(map[string]any)
	if rm["billDays"] != 3 || rm["eventDays"] != 0 || rm["popupDisabled"] != true {
		t.Fatalf("提醒设置结果不对：%v", rm)
	}
	p2 := newPrefsStore(pdir).load()
	if remindBillDays(p2) != 3 || remindEventDays(p2) != 0 || !p2.RemindPopupDisabled {
		t.Fatalf("提醒设置读回不对：%+v", p2)
	}
	// 局部补丁只改账单天数，不影响事件天数与气泡开关
	res = savePrefsPatch(ps, map[string]any{"remind": map[string]any{"billDays": 10.0}}, true)
	if !okOf(res) {
		t.Fatalf("局部提醒补丁应成功：%v", res)
	}
	p3 := ps.load()
	if remindBillDays(p3) != 10 || remindEventDays(p3) != 0 || !p3.RemindPopupDisabled {
		t.Fatalf("局部补丁不应影响其他提醒设置：%+v", p3)
	}
	// 非法值
	for _, bad := range []any{366.0, -1.0, 1.5, "7"} {
		r := savePrefsPatch(ps, map[string]any{"remind": map[string]any{"eventDays": bad}}, true)
		if okOf(r) || !strings.Contains(errOf(r), "0–365") {
			t.Fatalf("eventDays=%v 应被拒绝：%v", bad, r)
		}
	}
	if r := savePrefsPatch(ps, map[string]any{"remind": map[string]any{"popupDisabled": "yes"}}, true); okOf(r) {
		t.Fatalf("popupDisabled 非布尔应被拒绝：%v", r)
	}
	// 事项提醒 / 周期账单提醒总开关：默认开，可单独关闭并持久化
	res = savePrefsPatch(ps, map[string]any{"remind": map[string]any{"itemRemind": false}}, true)
	if !okOf(res) {
		t.Fatalf("关闭事项提醒应成功：%v", res)
	}
	rm4 := res["prefs"].(map[string]any)["remind"].(map[string]any)
	if rm4["itemRemind"] != false || rm4["billRemind"] != true {
		t.Fatalf("总开关结果不对：%v", rm4)
	}
	p4 := ps.load()
	if !p4.RemindItemDisabled || p4.RemindBillDisabled {
		t.Fatalf("总开关持久化不对：%+v", p4)
	}
	res = savePrefsPatch(ps, map[string]any{"remind": map[string]any{"billRemind": false}}, true)
	rm5 := res["prefs"].(map[string]any)["remind"].(map[string]any)
	if rm5["billRemind"] != false || rm5["itemRemind"] != false {
		t.Fatalf("关闭周期账单提醒后状态不对：%v", rm5)
	}
	res = savePrefsPatch(ps, map[string]any{"remind": map[string]any{"itemRemind": true}}, true)
	rm6 := res["prefs"].(map[string]any)["remind"].(map[string]any)
	if rm6["itemRemind"] != true || rm6["billRemind"] != false {
		t.Fatalf("只开启事项提醒不应影响账单开关：%v", rm6)
	}
	if r := savePrefsPatch(ps, map[string]any{"remind": map[string]any{"billRemind": "no"}}, true); okOf(r) {
		t.Fatalf("billRemind 非布尔应被拒绝：%v", r)
	}
	if r := savePrefsPatch(ps, map[string]any{"remind": "bad"}, true); okOf(r) {
		t.Fatalf("remind 非对象应被拒绝：%v", r)
	}
}

func TestV5OldRecurringFormatNormalizedOnLoad(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	now := float64(nowMs())
	body := createInitialState(nowMs())
	expCat := catID(t, body, "expense", "餐饮")
	// 旧开发版数据：周期账单只有 nextDate/time，没有 day/month；事件提醒时间带秒
	doc := map[string]any{
		"format": dataFormat, "schemaVersion": 5,
		"items": body.Items, "categories": body.Categories, "logs": []any{}, "anniversaries": []any{},
		"recurring": []any{map[string]any{
			"id": "rec-old-1", "name": "视频会员", "kind": "expense", "amount": 25.0,
			"categoryId": expCat, "cycle": "monthly", "nextDate": "2027-01-15", "time": "09:30:05",
			"enabled": true, "createdAt": now, "updatedAt": now,
		}},
		"reminders": []any{map[string]any{
			"id": "rem-old-1", "title": "体检", "date": "2027-01-10", "time": "09:30:45",
			"done": false, "repeat": "none", "createdAt": now, "updatedAt": now,
		}},
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(st.dataFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	rec := got.Recurring[0].(map[string]any)
	if rec["day"] != 15.0 {
		t.Fatalf("旧周期账单应补齐 day=15：%v", rec)
	}
	if _, has := rec["time"]; has {
		t.Fatalf("旧周期账单的 time 应被移除：%v", rec)
	}
	rem := got.Reminders[0].(map[string]any)
	if rem["time"] != "09:30" {
		t.Fatalf("旧事件提醒时间应截为 HH:mm：%v", rem)
	}
}

func TestV5OldLedgerNameNormalizedOnLoad(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	now := float64(nowMs())
	body := createInitialState(nowMs())
	addItem(&body, map[string]any{"name": "账本", "type": "money"})
	doc := map[string]any{
		"format": dataFormat, "schemaVersion": 5,
		"items": body.Items, "categories": body.Categories, "logs": []any{}, "anniversaries": []any{},
		"recurring": []any{}, "reminders": []any{},
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(st.dataFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	if name := got.Items[0].(map[string]any)["name"]; name != "账单" {
		t.Fatalf("旧数据里的账本应自动改名为账单：%v", name)
	}

	// 旧备份同样兼容
	bakBody := createInitialState(nowMs())
	addItem(&bakBody, map[string]any{"name": "账本", "type": "money"})
	bak := map[string]any{
		"format": backupFormat, "version": backupVersion, "exportedAt": "2026-12-30T00:00:00.000Z",
		"data": bakBody.toAny(),
	}
	braw, _ := json.Marshal(bak)
	parsed := parseBackup(string(braw))
	if !okOf(parsed) {
		t.Fatalf("含旧账本名的备份应可导入：%s", errOf(parsed))
	}
	pb := parsed["data"].(stateBody)
	if name := pb.Items[0].(map[string]any)["name"]; name != "账单" {
		t.Fatalf("旧备份里的账本应自动改名为账单：%v", name)
	}
	_ = now
}
