package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func daysAgo(n int) string {
	return localDateStr(time.Now().AddDate(0, 0, -n))
}

func addItem(body *stateBody, over map[string]any) map[string]any {
	ts := float64(time.Now().UnixMilli())
	it := map[string]any{
		"id": uuidV4(), "name": "锻炼", "type": "check", "unit": "", "active": true,
		"createdAt": ts, "updatedAt": ts,
	}
	for k, v := range over {
		it[k] = v
	}
	body.Items = append(body.Items, it)
	return it
}

func addLog(body *stateBody, over map[string]any) map[string]any {
	ts := float64(time.Now().UnixMilli())
	l := map[string]any{"id": uuidV4(), "note": "", "createdAt": ts, "updatedAt": ts}
	for k, v := range over {
		l[k] = v
	}
	body.Logs = append(body.Logs, l)
	return l
}

func catID(t *testing.T, body stateBody, kind, name string) string {
	t.Helper()
	for _, raw := range body.Categories {
		c := raw.(map[string]any)
		if c["kind"] == kind && c["name"] == name {
			return c["id"].(string)
		}
	}
	t.Fatalf("缺少分类 %s/%s", kind, name)
	return ""
}

func cloneState(t *testing.T, body stateBody) stateBody {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var out stateBody
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func okOf(res map[string]any) bool {
	b, _ := res["ok"].(bool)
	return b
}

func errOf(res map[string]any) string {
	s, _ := res["error"].(string)
	return s
}

func TestFirstLaunch(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(res)
	}
	if res["source"] != "new" {
		t.Fatalf("source = %v", res["source"])
	}
	body := res["data"].(stateBody)
	if len(body.Items) != 1 || len(body.Logs) != 0 {
		t.Fatalf("新数据应自带一个默认账单事项：items=%d logs=%d", len(body.Items), len(body.Logs))
	}
	bill := body.Items[0].(map[string]any)
	if bill["name"] != ledgerName || bill["type"] != "money" || bill["active"] != true || bill["order"] != 1.0 {
		t.Fatalf("默认账单事项字段不对：%v", bill)
	}
	if err := validateState(body.toAny(), "", time.Now()); err != nil {
		t.Fatalf("初始数据应通过校验：%v", err)
	}
	if len(body.Categories) != len(defaultExpense)+len(defaultIncome) {
		t.Fatalf("分类数 = %d", len(body.Categories))
	}
	expBuiltin, incBuiltin := 0, 0
	for _, raw := range body.Categories {
		c := raw.(map[string]any)
		if c["builtin"] != true {
			t.Fatal("默认分类应带 builtin")
		}
		if c["kind"] == "expense" {
			expBuiltin++
		}
		if c["kind"] == "income" {
			incBuiltin++
		}
		if len(c["id"].(string)) != 36 {
			t.Fatalf("id 应为 UUID：%v", c["id"])
		}
	}
	if expBuiltin != 10 || incBuiltin != 6 {
		t.Fatalf("内置支出 %d 收入 %d", expBuiltin, incBuiltin)
	}
	if _, err := os.Stat(st.dataFile); err != nil {
		t.Fatal("data.json 未落盘")
	}
}

func TestSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := st.loadData()["data"].(stateBody)

	item := addItem(&body, nil)
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(0), "value": 1.0})

	saved := st.saveData(body.toAny())
	if !okOf(saved) {
		t.Fatal(errOf(saved))
	}
	// 首次启动落盘的初始空数据会被备份成 .bak
	var bak stateBody
	b, _ := os.ReadFile(st.bakFile)
	if err := json.Unmarshal(b, &bak); err != nil {
		t.Fatal(err)
	}
	if len(bak.Items) != 1 || bak.Items[0].(map[string]any)["name"] != ledgerName {
		t.Fatalf("首次保存的 .bak 应为初始默认账单：%v", bak.Items)
	}

	if second := st.saveData(body.toAny()); !okOf(second) {
		t.Fatal(errOf(second))
	}
	b, _ = os.ReadFile(st.bakFile)
	_ = json.Unmarshal(b, &bak)
	if len(bak.Items) != 2 {
		t.Fatalf("第二次保存时 .bak 应为第一版数据（账单 + 打卡），实际 items=%d", len(bak.Items))
	}

	loaded := newStorage(dir).loadData()
	if !okOf(loaded) || loaded["source"] != "main" {
		t.Fatalf("loaded = %v", loaded)
	}
	lb := loaded["data"].(stateBody)
	if len(lb.Items) != 2 || len(lb.Logs) != 1 {
		t.Fatalf("读回的数据条数不对：items=%d logs=%d", len(lb.Items), len(lb.Logs))
	}
	log0 := lb.Logs[0].(map[string]any)
	if log0["itemId"] != item["id"] || log0["note"] != "" {
		t.Fatal("读回的记录内容不对")
	}
}

func TestRejectInvalidKeepsFile(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := st.loadData()["data"].(stateBody)
	item := addItem(&body, nil)
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(0), "value": 1.0})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	before, _ := os.ReadFile(st.dataFile)

	body.Logs[0].(map[string]any)["value"] = 2.0
	bad := st.saveData(body.toAny())
	if okOf(bad) {
		t.Fatal("value=2 的打卡应被拒绝")
	}
	if !strings.Contains(errOf(bad), "value 必须为 1") {
		t.Fatalf("错误信息不对：%s", errOf(bad))
	}
	after, _ := os.ReadFile(st.dataFile)
	if string(before) != string(after) {
		t.Fatal("非法保存不应改动原文件")
	}
}

func TestValidateRules(t *testing.T) {
	body := createInitialState(nowMs())
	check := addItem(&body, map[string]any{"name": "锻炼", "type": "check"})
	number := addItem(&body, map[string]any{"name": "体重", "type": "number", "unit": "kg"})
	money := addItem(&body, map[string]any{"name": "账单", "type": "money"})
	d := daysAgo(0)

	// 基础合法
	addLog(&body, map[string]any{"itemId": check["id"], "date": d, "value": 1.0})
	addLog(&body, map[string]any{"itemId": number["id"], "date": d, "value": 72.5})
	addLog(&body, map[string]any{"itemId": money["id"], "date": d, "kind": "expense",
		"categoryId": catID(t, body, "expense", "餐饮"), "amount": 28.5})
	if err := validateState(body.toAny(), "", time.Now()); err != nil {
		t.Fatalf("基础数据应合法：%v", err)
	}

	mustErr := func(st stateBody, part string) {
		t.Helper()
		err := validateState(st.toAny(), "", time.Now())
		if err == nil {
			t.Fatalf("应被拒绝（期望包含 %q）", part)
		}
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("错误信息 %q 不含 %q", err.Error(), part)
		}
	}

	// 打卡同天重复
	s := cloneState(t, body)
	addLog(&s, map[string]any{"itemId": check["id"], "date": d, "value": 1.0})
	mustErr(s, "多条打卡记录")

	// 记数同天重复
	s = cloneState(t, body)
	addLog(&s, map[string]any{"itemId": number["id"], "date": d, "value": 71.0})
	mustErr(s, "多条记数记录")

	// 记账同天多条合法
	s = cloneState(t, body)
	addLog(&s, map[string]any{"itemId": money["id"], "date": d, "kind": "expense",
		"categoryId": catID(t, s, "expense", "交通"), "amount": 4.0})
	if err := validateState(s.toAny(), "", time.Now()); err != nil {
		t.Fatalf("记账同日多条应合法：%v", err)
	}

	// 金额 0 / 负数 / 三位小数
	for _, bad := range []float64{0, -1, 1.234} {
		s = cloneState(t, body)
		s.Logs[2].(map[string]any)["amount"] = bad
		if err := validateState(s.toAny(), "", time.Now()); err == nil {
			t.Fatalf("金额 %v 应被拒绝", bad)
		}
	}

	// 分类与收支方向不一致
	s = cloneState(t, body)
	s.Logs[2].(map[string]any)["kind"] = "income"
	mustErr(s, "分类与收支方向不一致")

	// 不存在的分类
	s = cloneState(t, body)
	s.Logs[2].(map[string]any)["categoryId"] = "missing"
	mustErr(s, "不存在的分类")

	// 未来日期
	s = cloneState(t, body)
	s.Logs[0].(map[string]any)["date"] = daysAgo(-1)
	mustErr(s, "晚于今天")

	// 名称 / 单位 / 备注长度
	s = cloneState(t, body)
	s.Items[0].(map[string]any)["name"] = "一二三四五六七八九十一二三四五六七"
	mustErr(s, "超过 16 个字")

	s = cloneState(t, body)
	s.Items[0].(map[string]any)["unit"] = "kg"
	mustErr(s, "只有记数事项可以设置单位")

	s = cloneState(t, body)
	s.Logs[2].(map[string]any)["note"] = strings.Repeat("x", 31)
	mustErr(s, "备注超过 30 个字")
}

func TestCategoryRules(t *testing.T) {
	body := createInitialState(nowMs())
	for _, raw := range body.Categories {
		c := raw.(map[string]any)
		if c["kind"] == "income" {
			c["hidden"] = true
		}
	}
	err := validateState(body.toAny(), "", time.Now())
	if err == nil || !strings.Contains(err.Error(), "收入分类至少要有 1 个未隐藏的") {
		t.Fatalf("全隐藏分类应被拒绝：%v", err)
	}

	dup := createInitialState(nowMs())
	for _, raw := range dup.Categories {
		c := raw.(map[string]any)
		if c["kind"] == "expense" && c["name"] == "餐饮" {
			c["name"] = "其他"
		}
	}
	err = validateState(dup.toAny(), "", time.Now())
	if err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("同组重名应被拒绝：%v", err)
	}
}

func TestBackupRoundTrip(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	stA := newStorage(dirA)
	body := stA.loadData()["data"].(stateBody)
	item := addItem(&body, map[string]any{"name": "体重", "type": "number", "unit": "kg"})
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(1), "value": 72.5})
	money := body.Items[0].(map[string]any) // 首次启动自带的默认账单
	addLog(&body, map[string]any{"itemId": money["id"], "date": daysAgo(0), "kind": "expense",
		"categoryId": catID(t, body, "expense", "餐饮"), "amount": 19.9, "note": "午饭"})
	if res := stA.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}

	backupPath := filepath.Join(dirA, "backup.json")
	exp := stA.exportBackup(body.toAny(), backupPath)
	if !okOf(exp) {
		t.Fatal(errOf(exp))
	}
	rawBytes, _ := os.ReadFile(backupPath)
	var raw map[string]any
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["format"] != "bolog-backup" || raw["version"] != 1.0 || raw["exportedAt"] == nil {
		t.Fatalf("备份外壳不对：%v", raw["format"])
	}
	if raw["data"].(map[string]any)["schemaVersion"] != float64(schemaVersion) {
		t.Fatalf("备份 data.schemaVersion 应为 %d", schemaVersion)
	}

	read := stA.readBackupFile(backupPath)
	if !okOf(read) {
		t.Fatal(errOf(read))
	}
	preview := read["preview"].(map[string]any)
	if preview["items"] != 2 || preview["logs"] != 2 || preview["categories"] != 16 {
		t.Fatalf("preview 不对：%v", preview)
	}

	stB := newStorage(dirB)
	stB.loadData()
	// 模拟真实路径：数据经 JSON 序列化传给前端、再传回 replaceData
	roundTrip, _ := json.Marshal(read["data"])
	var back any
	_ = json.Unmarshal(roundTrip, &back)
	rep := stB.replaceData(back)
	if !okOf(rep) {
		t.Fatal(errOf(rep))
	}
	reloaded := newStorage(dirB).loadData()
	if !okOf(reloaded) {
		t.Fatal("重新读取失败")
	}
	lb := reloaded["data"].(stateBody)
	if len(lb.Items) != 2 || len(lb.Items) != 2 || len(lb.Categories) != 16 {
		t.Fatal("导入后的数据条数不对")
	}
	log1 := lb.Logs[1].(map[string]any)
	if log1["amount"] != 19.9 {
		t.Fatalf("amount = %v", log1["amount"])
	}
}

func TestParseBackupRejects(t *testing.T) {
	mustFail := func(res map[string]any, part string) {
		t.Helper()
		if okOf(res) {
			t.Fatalf("应失败（%q）", part)
		}
		if !strings.Contains(errOf(res), part) {
			t.Fatalf("错误 %q 不含 %q", errOf(res), part)
		}
	}

	mustFail(parseBackup("not json"), "JSON")
	mustFail(parseBackup(`{"format":"other","version":1,"data":{}}`), "不是 BoLog 备份")
	mustFail(parseBackup(`{"format":"bolog-backup","version":2,"data":{}}`), "版本不受支持")

	goodBody := createInitialState(nowMs())
	goodBytes, _ := buildBackup(goodBody.toAny())
	if res := parseBackup(string(goodBytes)); !okOf(res) {
		t.Fatal(errOf(res))
	}

	var good map[string]any
	_ = json.Unmarshal(goodBytes, &good)

	badItems := cloneMap(good)
	badItems["data"].(map[string]any)["items"] = "oops"
	b, _ := json.Marshal(badItems)
	mustFail(parseBackup(string(b)), "校验失败")

	missingLogs := cloneMap(good)
	delete(missingLogs["data"].(map[string]any), "logs")
	b, _ = json.Marshal(missingLogs)
	mustFail(parseBackup(string(b)), "校验失败")

	mustFail(parseBackup(`{"format":"bolog-backup","version":1}`), "缺少 data")

	st := newStorage(t.TempDir())
	if res := st.readBackupFile(filepath.Join(t.TempDir(), "nope.json")); okOf(res) {
		t.Fatal("不存在的文件应失败")
	}
}

func cloneMap(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func TestRecoverFromBak(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := st.loadData()["data"].(stateBody)
	item := addItem(&body, map[string]any{"name": "锻炼", "type": "check"})
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(0), "value": 1.0})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	// 再保存一次，让第一版进入 .bak
	item["name"] = "晨练"
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	// data.json = 晨练，.bak = 锻炼
	if err := os.WriteFile(st.dataFile, []byte("{ broken json"), 0644); err != nil {
		t.Fatal(err)
	}

	recovered := newStorage(dir).loadData()
	if !okOf(recovered) || recovered["source"] != "backup" || recovered["recovered"] != true {
		t.Fatalf("应从 .bak 恢复：%v", recovered)
	}
	if !strings.Contains(recovered["notice"].(string), "已从上次备份恢复") {
		t.Fatalf("notice = %v", recovered["notice"])
	}
	rb := recovered["data"].(stateBody)
	if len(rb.Items) != 2 || rb.Items[1].(map[string]any)["name"] != "锻炼" {
		t.Fatalf("应恢复为 .bak 里的 锻炼：%v", rb.Items)
	}
	// 已恢复写回
	again := newStorage(dir).loadData()
	if again["source"] != "main" {
		t.Fatal("恢复后应写回主文件")
	}
	// 坏文件被隔离
	entries, _ := os.ReadDir(dir)
	found := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "data.corrupt-") {
			found = true
		}
	}
	if !found {
		t.Fatal("坏文件应另存为 data.corrupt-*")
	}
	// .bak 没被坏文件覆盖
	var bak stateBody
	b, _ := os.ReadFile(st.bakFile)
	_ = json.Unmarshal(b, &bak)
	if len(bak.Items) != 2 || bak.Items[1].(map[string]any)["name"] != "锻炼" {
		t.Fatalf(".bak 应保持为 锻炼：%v", bak.Items)
	}
}

func TestRecoverFreshWhenBothBroken(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	st.loadData()
	if err := os.WriteFile(st.dataFile, []byte("garbage"), 0644); err != nil {
		t.Fatal(err)
	}
	res := newStorage(dir).loadData()
	if !okOf(res) || res["source"] != "new" || res["recovered"] != true {
		t.Fatalf("应重建空数据：%v", res)
	}
	if !strings.Contains(res["notice"].(string), "没有可用备份") {
		t.Fatalf("notice = %v", res["notice"])
	}
	b := res["data"].(stateBody)
	if len(b.Items) != 1 || b.Items[0].(map[string]any)["name"] != ledgerName || len(b.Categories) != 16 {
		t.Fatalf("重建数据不对：items=%d categories=%d", len(b.Items), len(b.Categories))
	}
	entries, _ := os.ReadDir(dir)
	found := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "data.corrupt-") {
			found = true
		}
	}
	if !found {
		t.Fatal("坏文件应被隔离")
	}
}

func TestAtomicWriteFailureKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := st.loadData()["data"].(stateBody)
	item := addItem(&body, map[string]any{"name": "锻炼", "type": "check"})
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(0), "value": 1.0})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	before, _ := os.ReadFile(st.dataFile)

	// 让临时文件路径变成一个目录，写入会失败
	if err := os.Mkdir(st.tmpFile, 0755); err != nil {
		t.Fatal(err)
	}
	item["name"] = "不应写入"
	res := st.saveData(body.toAny())
	if okOf(res) || !strings.Contains(errOf(res), "写入失败") {
		t.Fatalf("应写入失败：%v", res)
	}
	after, _ := os.ReadFile(st.dataFile)
	if string(before) != string(after) {
		t.Fatal("写入失败后原 data.json 不应改变")
	}
	_ = os.Remove(st.tmpFile)

	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	if newStorage(dir).loadData()["data"].(stateBody).Items[1].(map[string]any)["name"] != "不应写入" {
		t.Fatal("清理后应能正常保存")
	}
}

func TestValidateDateStr(t *testing.T) {
	valid := []string{"2024-02-29", "2026-12-24", "2000-01-01"}
	for _, s := range valid {
		if !isValidDateStr(s) {
			t.Fatalf("%s 应有效", s)
		}
	}
	invalid := []string{"2023-02-29", "2026-13-01", "2026-1-1", "abcd-ef-gh", "0099-01-01", "0000-01-01", ""}
	for _, s := range invalid {
		if isValidDateStr(s) {
			t.Fatalf("%s 应无效", s)
		}
	}
}

// Windows x64 下 OPENFILENAMEW 结构体大小必须为 152 字节
func TestOpenFileNameSize(t *testing.T) {
	if sz := openFileNameSize(); sz != 152 {
		t.Fatalf("openFileName 大小 = %d，期望 152", sz)
	}
}

// 关键字段偏移与 Win32 OPENFILENAMEW（x64）逐项对齐
func TestOpenFileNameOffsets(t *testing.T) {
	var o openFileName
	cases := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"lStructSize", unsafe.Offsetof(o.lStructSize), 0},
		{"hwndOwner", unsafe.Offsetof(o.hwndOwner), 8},
		{"lpstrFilter", unsafe.Offsetof(o.lpstrFilter), 24},
		{"nFilterIndex", unsafe.Offsetof(o.nFilterIndex), 44},
		{"lpstrFile", unsafe.Offsetof(o.lpstrFile), 48},
		{"nMaxFile", unsafe.Offsetof(o.nMaxFile), 56},
		{"lpstrInitialDir", unsafe.Offsetof(o.lpstrInitialDir), 80},
		{"lpstrTitle", unsafe.Offsetof(o.lpstrTitle), 88},
		{"flags", unsafe.Offsetof(o.flags), 96},
		{"lpstrDefExt", unsafe.Offsetof(o.lpstrDefExt), 104},
		{"lpfnHook", unsafe.Offsetof(o.lpfnHook), 120},
		{"dwReserved", unsafe.Offsetof(o.dwReserved), 144},
		{"flagsEx", unsafe.Offsetof(o.flagsEx), 148},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Fatalf("%s 偏移 = %d，期望 %d", c.name, c.got, c.want)
		}
	}
}

func TestSingletonMoneyItem(t *testing.T) {
	ts := float64(nowMs())

	// 校验层：直接出现两个记账事项应被拒绝
	body := createInitialState(nowMs())
	addItem(&body, map[string]any{"name": "记账", "type": "money", "createdAt": ts - 1000, "updatedAt": ts - 1000})
	addItem(&body, map[string]any{"name": "会员", "type": "money", "createdAt": ts - 500, "updatedAt": ts - 500})
	err := validateState(body.toAny(), "", time.Now())
	if err == nil || !strings.Contains(err.Error(), "只能有一个记账事项") {
		t.Fatalf("两个记账事项应被拒绝：%v", err)
	}

	// 读取旧数据：多个记账事项自动合并到最早启用的一个，记录改挂，磁盘写回
	dir := t.TempDir()
	st := newStorage(dir)
	legacy := createInitialState(nowMs())
	a := addItem(&legacy, map[string]any{"name": "旧账本", "type": "money", "createdAt": ts - 2000, "updatedAt": ts - 2000})
	b := addItem(&legacy, map[string]any{"name": "会员", "type": "money", "createdAt": ts - 1000, "updatedAt": ts - 1000})
	addItem(&legacy, map[string]any{"name": "停用账本", "type": "money", "active": false, "createdAt": ts - 3000, "updatedAt": ts - 3000})
	cat := catID(t, legacy, "expense", "餐饮")
	addLog(&legacy, map[string]any{"itemId": a["id"], "date": daysAgo(0), "kind": "expense", "categoryId": cat, "amount": 10.0})
	addLog(&legacy, map[string]any{"itemId": b["id"], "date": daysAgo(0), "kind": "expense", "categoryId": cat, "amount": 20.0})
	doc := dataDoc{Format: dataFormat, SchemaVersion: 1, Items: legacy.Items, Categories: legacy.Categories, Logs: legacy.Logs}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(st.dataFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	if len(got.Items) != 1 || got.Items[0].(map[string]any)["id"] != a["id"] || got.Items[0].(map[string]any)["name"] != ledgerName {
		t.Fatalf("应只保留最早启用的记账事项并改名账单：%v", got.Items)
	}
	for _, rawLog := range got.Logs {
		l := rawLog.(map[string]any)
		if l["itemId"] != a["id"] {
			t.Fatalf("记录应改挂到保留的记账事项：%v", l["itemId"])
		}
	}
	var disk dataDoc
	diskBytes, _ := os.ReadFile(st.dataFile)
	if err := json.Unmarshal(diskBytes, &disk); err != nil {
		t.Fatal(err)
	}
	if len(disk.Items) != 1 {
		t.Fatalf("迁移后应写回磁盘，实际 items=%d", len(disk.Items))
	}
	// 再读一次不应重复迁移
	again := newStorage(dir).loadData()
	if !okOf(again) || len(again["data"].(stateBody).Items) != 1 {
		t.Fatalf("二次读取异常：%v", again)
	}

	// 旧备份含多个记账事项：导入校验前合并
	bak := createInitialState(nowMs())
	bak.SchemaVersion = 1
	x := addItem(&bak, map[string]any{"name": "账本一", "type": "money", "createdAt": ts - 100, "updatedAt": ts - 100})
	y := addItem(&bak, map[string]any{"name": "账本二", "type": "money", "createdAt": ts - 50, "updatedAt": ts - 50})
	cat2 := catID(t, bak, "expense", "交通")
	addLog(&bak, map[string]any{"itemId": y["id"], "date": daysAgo(0), "kind": "expense", "categoryId": cat2, "amount": 5.0})
	doc2 := backupDoc{Format: backupFormat, Version: backupVersion, ExportedAt: "2026-12-25T00:00:00.000Z", Data: bak}
	braw, _ := json.Marshal(doc2)
	parsed := parseBackup(string(braw))
	if !okOf(parsed) {
		t.Fatal(errOf(parsed))
	}
	pb := parsed["data"].(stateBody)
	if len(pb.Items) != 1 || pb.Items[0].(map[string]any)["id"] != x["id"] || pb.Items[0].(map[string]any)["name"] != ledgerName {
		t.Fatalf("备份导入应合并为一个记账事项并改名账单：%v", pb.Items)
	}
	if pb.Logs[0].(map[string]any)["itemId"] != x["id"] {
		t.Fatal("备份导入后记录应改挂到保留的记账事项")
	}
}

func TestNameAndDeletionRules(t *testing.T) {
	mustErr := func(st stateBody, part string) {
		t.Helper()
		err := validateState(st.toAny(), "", time.Now())
		if err == nil {
			t.Fatalf("应被拒绝（期望包含 %q）", part)
		}
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("错误 %q 不含 %q", err.Error(), part)
		}
	}
	base := createInitialState(nowMs())
	addItem(&base, map[string]any{"name": "体重", "type": "number", "unit": "kg"})

	// 同名（不论启用 / 停用 / 已删除）都不允许
	s := cloneState(t, base)
	addItem(&s, map[string]any{"name": "体重", "type": "number", "unit": "kg", "active": false})
	mustErr(s, "事项名称重复")

	now := float64(nowMs())
	s = cloneState(t, base)
	addItem(&s, map[string]any{"name": "体重", "type": "number", "unit": "kg", "active": false, "deletedAt": now})
	mustErr(s, "事项名称重复")

	// 已删除事项：active 必须为 false、deletedAt 合法
	s = cloneState(t, base)
	del := addItem(&s, map[string]any{"name": "跑步", "type": "check", "active": false, "deletedAt": now})
	if err := validateState(s.toAny(), "", time.Now()); err != nil {
		t.Fatalf("已删除事项应合法：%v", err)
	}
	del["active"] = true
	mustErr(s, "active 必须为 false")

	s = cloneState(t, base)
	bad := addItem(&s, map[string]any{"name": "游泳", "type": "check", "active": false})
	bad["deletedAt"] = "yesterday"
	mustErr(s, "deletedAt 无效")

	// 名称按类型隔离：不同类型可以同名（打卡「锻炼」与记数「锻炼」并存）
	s = cloneState(t, base)
	addItem(&s, map[string]any{"name": "体重", "type": "check", "active": true})
	if err := validateState(s.toAny(), "", time.Now()); err != nil {
		t.Fatalf("不同类型同名应合法（记数体重 + 打卡体重）：%v", err)
	}
	s = cloneState(t, base)
	addItem(&s, map[string]any{"name": "体重", "type": "check", "active": false, "deletedAt": now})
	if err := validateState(s.toAny(), "", time.Now()); err != nil {
		t.Fatalf("不同类型同名（已删除的打卡体重）应合法：%v", err)
	}

	// 账单名称固定为「账单」；其他类型也可以叫「账单」（与账单不同类型）
	s = cloneState(t, base)
	addItem(&s, map[string]any{"name": "会员", "type": "money"})
	mustErr(s, "账单名称必须为「账单」")

	s = cloneState(t, base)
	addItem(&s, map[string]any{"name": "账单", "type": "money"})
	addItem(&s, map[string]any{"name": "账单", "type": "check", "active": true})
	if err := validateState(s.toAny(), "", time.Now()); err != nil {
		t.Fatalf("账单与同名打卡事项应合法：%v", err)
	}
}

func TestSoftDeleteRestoreAndPurge(t *testing.T) {
	st := newStorage(t.TempDir())
	body := st.loadData()["data"].(stateBody)
	item := addItem(&body, map[string]any{"name": "晨跑", "type": "check"})
	date := daysAgo(0)
	addLog(&body, map[string]any{"itemId": item["id"], "date": date, "value": 1.0})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}

	// 删除（30 天内）：数据保留，可按记录恢复（Items[0] 是默认账单，晨跑在 Items[1]）
	now := nowMs()
	item["active"] = false
	item["deletedAt"] = float64(now - 10*24*3600*1000)
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	reloaded := newStorage(st.dataDir).loadData()["data"].(stateBody)
	if len(reloaded.Items) != 2 || len(reloaded.Logs) != 1 {
		t.Fatalf("30 天内已删除事项和记录应保留：items=%d logs=%d", len(reloaded.Items), len(reloaded.Logs))
	}
	// 恢复：去掉 deletedAt 并启用，记录仍在
	it := reloaded.Items[1].(map[string]any)
	delete(it, "deletedAt")
	it["active"] = true
	if res := st.saveData(reloaded.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	restored := newStorage(st.dataDir).loadData()["data"].(stateBody)
	if len(restored.Items) != 2 || restored.Items[1].(map[string]any)["active"] != true || len(restored.Logs) != 1 {
		t.Fatal("恢复后事项与记录应完好")
	}

	// 超过 30 天：加载时自动彻底清除事项与其记录
	restored.Items[1].(map[string]any)["active"] = false
	restored.Items[1].(map[string]any)["deletedAt"] = float64(nowMs() - 31*24*3600*1000)
	if res := st.saveData(restored.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	purged := newStorage(st.dataDir).loadData()["data"].(stateBody)
	if len(purged.Items) != 1 || len(purged.Logs) != 0 || purged.Items[0].(map[string]any)["name"] != ledgerName {
		t.Fatalf("超过 30 天应彻底清除晨跑并保留默认账单：items=%d logs=%d", len(purged.Items), len(purged.Logs))
	}
	disk, _ := os.ReadFile(st.dataFile)
	var doc dataDoc
	_ = json.Unmarshal(disk, &doc)
	if len(doc.Items) != 1 || len(doc.Logs) != 0 || doc.SchemaVersion != schemaVersion {
		t.Fatalf("清理结果应写回磁盘：items=%d logs=%d", len(doc.Items), len(doc.Logs))
	}
}

func TestV1MigrationDuplicateNames(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	nowTs := nowMs()
	legacy := createInitialState(nowMs())
	// 两个同名「体重」，均停用；同类型合并，保留最早创建的（同一天冲突取 updatedAt 较新）
	w1 := addItem(&legacy, map[string]any{"name": "体重", "type": "number", "unit": "kg", "active": false,
		"createdAt": float64(nowTs - 2000), "updatedAt": float64(nowTs - 2000)})
	w2 := addItem(&legacy, map[string]any{"name": "体重", "type": "number", "unit": "kg", "active": false,
		"createdAt": float64(nowTs - 1000), "updatedAt": float64(nowTs - 1000)})
	l1 := addLog(&legacy, map[string]any{"itemId": w1["id"], "date": daysAgo(0), "value": 70.5, "updatedAt": float64(nowTs - 500)})
	addLog(&legacy, map[string]any{"itemId": w2["id"], "date": daysAgo(0), "value": 71.5, "updatedAt": float64(nowTs - 100)})
	addLog(&legacy, map[string]any{"itemId": w2["id"], "date": daysAgo(1), "value": 72.5})
	// 同名但类型不同：保留数据，后来者自动改名
	r1 := addItem(&legacy, map[string]any{"name": "晨练", "type": "check", "createdAt": float64(nowTs - 3000), "updatedAt": float64(nowTs - 3000)})
	r2 := addItem(&legacy, map[string]any{"name": "晨练", "type": "number", "unit": "分钟", "createdAt": float64(nowTs - 500), "updatedAt": float64(nowTs - 500)})
	_ = r1
	_ = r2
	_ = l1

	doc := dataDoc{Format: dataFormat, SchemaVersion: 1, Items: legacy.Items, Categories: legacy.Categories, Logs: legacy.Logs}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(st.dataFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	if len(got.Items) != 3 { // 体重（合并后 1）+ 晨练（改名保留 2）
		t.Fatalf("迁移后事项数 = %d：%v", len(got.Items), got.Items)
	}
	var weight, runCheck, runNumber map[string]any
	for _, rawIt := range got.Items {
		it := rawIt.(map[string]any)
		switch it["name"] {
		case "体重":
			weight = it
		case "晨练":
			if it["type"] == "check" {
				runCheck = it
			} else {
				runNumber = it
			}
		default:
			if strings.HasPrefix(it["name"].(string), "晨练") {
				runNumber = it
			}
		}
	}
	if weight == nil || weight["id"] != w1["id"] {
		t.Fatalf("体重应保留最早创建的 %v：%v", w1["id"], got.Items)
	}
	if runCheck == nil || runNumber == nil || runCheck["name"] != "晨练" || runNumber["name"] != "晨练" {
		t.Fatalf("不同类型同名（打卡晨练 / 记数晨练）迁移后应保持同名：%v", got.Items)
	}
	if len(got.Logs) != 2 {
		t.Fatalf("迁移后记录数 = %d，期望 2（同日冲突合并为一条）", len(got.Logs))
	}
	gotDay0, gotDay1 := false, false
	for _, rawLog := range got.Logs {
		l := rawLog.(map[string]any)
		if l["itemId"] != w1["id"] {
			t.Fatalf("体重记录应全部挂到保留项：%v", l)
		}
		if l["date"] == daysAgo(0) {
			gotDay0 = true
			if l["value"] != 71.5 {
				t.Fatalf("同日冲突应保留 updatedAt 较新的 71.5，实际 %v", l["value"])
			}
		}
		if l["date"] == daysAgo(1) {
			gotDay1 = true
			if l["value"] != 72.5 {
				t.Fatalf("另一天记录应保留 72.5，实际 %v", l["value"])
			}
		}
	}
	if !gotDay0 || !gotDay1 {
		t.Fatal("迁移后应保留两天的记录")
	}
	// 写回后 schemaVersion 为 2
	var disk dataDoc
	diskBytes, _ := os.ReadFile(st.dataFile)
	_ = json.Unmarshal(diskBytes, &disk)
	if disk.SchemaVersion != schemaVersion {
		t.Fatalf("迁移后磁盘 schemaVersion = %d", disk.SchemaVersion)
	}
}

func TestResetDataOptions(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	now := nowMs()
	body := createFreshState(now)
	bill := body.Items[0].(map[string]any)
	addItem(&body, map[string]any{"name": "晨跑", "type": "check", "remindTime": "07:00", "remindLastDate": "2026-12-31"})
	addItem(&body, map[string]any{"name": "已删事项", "type": "check"})
	for _, raw := range body.Items {
		it := raw.(map[string]any)
		if it["name"] == "已删事项" {
			it["active"] = false
			it["deletedAt"] = float64(now - 1000)
		}
	}
	addLog(&body, map[string]any{"itemId": bill["id"], "date": todayLocal(), "kind": "expense", "categoryId": catID(t, body, "expense", "餐饮"), "amount": 12.0, "recurringId": "rec-x"})
	body.Anniversaries = append(body.Anniversaries, map[string]any{"id": uuidV4(), "name": "纪念日", "date": "2027-01-01", "remindBeforeDays": 3.0, "createdAt": float64(now), "updatedAt": float64(now)})
	body.Recurring = append(body.Recurring, map[string]any{
		"id": "rec-x", "name": "视频会员", "kind": "expense", "amount": 25.0, "categoryId": catID(t, body, "expense", "餐饮"),
		"cycle": "monthly", "day": 30.0, "nextDate": "2027-01-30", "enabled": true,
		"lastNotifiedDate": "2026-12-31", "createdAt": float64(now), "updatedAt": float64(now),
	})
	body.Reminders = append(body.Reminders, map[string]any{
		"id": "rem-x", "title": "体检", "date": "2027-01-10", "time": "09:00", "done": false, "repeat": "none",
		"lastNotifiedDate": "2026-12-31", "createdAt": float64(now), "updatedAt": float64(now),
	})
	body.Categories = append(body.Categories, map[string]any{
		"id": uuidV4(), "name": "自定义类", "kind": "expense", "hidden": false, "builtin": false, "createdAt": float64(now),
	})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}

	// 默认：只清记录与日子，保留事项 / 提醒 / 周期账单 / 分类；提醒标记重置
	res := st.ResetData(resetOptions{})
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	if len(got.Logs) != 0 || len(got.Anniversaries) != 0 {
		t.Fatalf("记录与日子应清空：logs=%d anns=%d", len(got.Logs), len(got.Anniversaries))
	}
	if len(got.Items) != 2 || len(got.Reminders) != 1 || len(got.Recurring) != 1 || len(got.Categories) != 17 {
		t.Fatalf("未勾选的设置应保留（已删除事项清掉）：items=%d reminders=%d recurring=%d cats=%d",
			len(got.Items), len(got.Reminders), len(got.Recurring), len(got.Categories))
	}
	if got.Items[1].(map[string]any)["remindLastDate"] != nil {
		t.Fatalf("保留事项的每日提醒标记应重置：%v", got.Items[1])
	}
	if got.Reminders[0].(map[string]any)["lastNotifiedDate"] != nil {
		t.Fatalf("保留提醒的已通知标记应重置：%v", got.Reminders[0])
	}
	if got.Recurring[0].(map[string]any)["lastNotifiedDate"] != nil {
		t.Fatalf("保留周期账单的已通知标记应重置：%v", got.Recurring[0])
	}

	// 仅清事项：事项回到默认账单，其余设置保留
	res = st.ResetData(resetOptions{Items: true})
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got = res["data"].(stateBody)
	if len(got.Items) != 1 || got.Items[0].(map[string]any)["name"] != ledgerName || got.Items[0].(map[string]any)["type"] != "money" {
		t.Fatalf("清事项后应只剩默认账单：%v", got.Items)
	}
	if len(got.Reminders) != 1 || len(got.Recurring) != 1 || len(got.Categories) != 17 {
		t.Fatalf("未勾选项应保留：rem=%d rec=%d cats=%d", len(got.Reminders), len(got.Recurring), len(got.Categories))
	}

	// 全部勾选：等同于首次使用的初始状态
	res = st.ResetData(resetOptions{Items: true, Reminders: true, Recurring: true, Categories: true})
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got = res["data"].(stateBody)
	if len(got.Logs) != 0 || len(got.Anniversaries) != 0 || len(got.Reminders) != 0 || len(got.Recurring) != 0 {
		t.Fatalf("全部勾选后应只剩初始数据：%+v", got)
	}
	if len(got.Items) != 1 || got.Items[0].(map[string]any)["name"] != ledgerName {
		t.Fatalf("初始事项应为默认账单：%v", got.Items)
	}
	if len(got.Categories) != 16 {
		t.Fatalf("分类应恢复默认 16 个：%d", len(got.Categories))
	}
	for _, raw := range got.Categories {
		if raw.(map[string]any)["name"] == "自定义类" {
			t.Fatalf("自定义分类应被清掉：%v", got.Categories)
		}
	}
	// 已落盘
	if disk := newStorage(dir).loadData(); !okOf(disk) || len(disk["data"].(stateBody).Logs) != 0 {
		t.Fatalf("重置结果应写回磁盘：%v", disk)
	}
}

func TestNewerSchemaDataProtectedFromDowngrade(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	// 模拟旧版程序打开了新版写入的数据：绝不能隔离成 corrupt 或重建空数据
	newer := `{"format":"bolog-data","schemaVersion":999,"items":[],"categories":[],"logs":[],"anniversaries":[],"recurring":[],"reminders":[]}`
	if err := os.WriteFile(st.dataFile, []byte(newer), 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if ok, _ := res["ok"].(bool); ok {
		t.Fatalf("更新版本的数据不应被旧版读取：%v", res)
	}
	if msg, _ := res["error"].(string); !strings.Contains(msg, "更新版本") || !strings.Contains(msg, "未被改动") {
		t.Fatalf("报错应说明来自更新版本且原文件未改动：%v", res)
	}
	// 原文件保持原样，没有产生 data.corrupt-* 或 data.bak.json
	b, _ := os.ReadFile(st.dataFile)
	if string(b) != newer {
		t.Fatalf("原数据文件不应被改动：%s", string(b))
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "data.corrupt-") {
			t.Fatalf("更新版本的数据不应被隔离：%s", e.Name())
		}
	}
	// 备份导入同样拒绝
	bakBody := map[string]any{"format": "bolog-data", "schemaVersion": 999.0, "items": []any{}, "categories": []any{}}
	bak := map[string]any{
		"format": backupFormat, "version": backupVersion, "exportedAt": "2026-12-31T00:00:00.000Z",
		"data": bakBody,
	}
	raw, _ := json.Marshal(bak)
	parsed := parseBackup(string(raw))
	if ok, _ := parsed["ok"].(bool); ok {
		t.Fatalf("更新版本的备份不应可导入：%v", parsed)
	}
	if msg, _ := parsed["error"].(string); !strings.Contains(msg, "更新版本") {
		t.Fatalf("备份报错应说明来自更新版本：%v", parsed)
	}
}
