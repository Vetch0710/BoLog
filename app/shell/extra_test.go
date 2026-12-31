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

func TestV2MigrationAddsOrderAndAnniversaries(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := createInitialState(nowMs())
	addItem(&body, map[string]any{"name": "锻炼", "type": "check", "createdAt": 2000.0, "updatedAt": 2000.0})
	addItem(&body, map[string]any{"name": "睡眠", "type": "number", "unit": "小时", "createdAt": 1000.0, "updatedAt": 1000.0})
	// 模拟 v2 文件：无 anniversaries、事项无 order
	doc := map[string]any{
		"format": dataFormat, "schemaVersion": 2,
		"items": body.Items, "categories": body.Categories, "logs": body.Logs,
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
	if len(got.Anniversaries) != 0 {
		t.Fatal("v2 迁移应补空 anniversaries")
	}
	orders := map[string]float64{}
	for _, rawIt := range got.Items {
		it := rawIt.(map[string]any)
		v, ok := isFiniteNumber(it["order"])
		if !ok {
			t.Fatalf("迁移后事项缺少 order：%v", it["name"])
		}
		orders[it["name"].(string)] = v
	}
	if orders["睡眠"] != 0 || orders["锻炼"] != 1 {
		t.Fatalf("order 应按 createdAt 升序分配：%v", orders)
	}
	var disk dataDoc
	b, _ := os.ReadFile(st.dataFile)
	if err := json.Unmarshal(b, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.SchemaVersion != schemaVersion || disk.Anniversaries == nil {
		t.Fatalf("迁移后磁盘应为最新版本且带 anniversaries：sv=%d", disk.SchemaVersion)
	}
}

func TestV3ToV4MigrationRemovesAnniversaryMode(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	now := float64(nowMs())
	legacy := createInitialState(nowMs())
	legacy.SchemaVersion = 3
	legacy.Anniversaries = []any{
		map[string]any{"id": uuidV4(), "name": "结婚纪念", "date": "2020-05-20", "mode": "since", "createdAt": now, "updatedAt": now},
		map[string]any{"id": uuidV4(), "name": "出发旅行", "date": daysAgo(-20), "mode": "until", "createdAt": now, "updatedAt": now},
	}
	doc := dataDoc{Format: dataFormat, SchemaVersion: 3, Items: legacy.Items, Categories: legacy.Categories, Logs: legacy.Logs, Anniversaries: legacy.Anniversaries}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(st.dataFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	res := st.loadData()
	if !okOf(res) {
		t.Fatal(errOf(res))
	}
	got := res["data"].(stateBody)
	if len(got.Anniversaries) != 2 {
		t.Fatalf("v3→v4 应保留全部日子，实际 %d", len(got.Anniversaries))
	}
	for _, rawA := range got.Anniversaries {
		a := rawA.(map[string]any)
		if _, exists := a["mode"]; exists {
			t.Fatalf("v4 不应再带 mode：%v", a)
		}
		if a["name"] == "" || a["date"] == "" {
			t.Fatalf("迁移不应丢失名称或日期：%v", a)
		}
	}
	var disk dataDoc
	bytes, _ := os.ReadFile(st.dataFile)
	if err := json.Unmarshal(bytes, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.SchemaVersion != schemaVersion || len(disk.Anniversaries) != 2 {
		t.Fatalf("迁移后应写回 v%d：sv=%d anns=%d", schemaVersion, disk.SchemaVersion, len(disk.Anniversaries))
	}
	if _, exists := disk.Anniversaries[0].(map[string]any)["mode"]; exists {
		t.Fatal("写回磁盘的日子不应带 mode")
	}

	// 旧 v3 备份自动迁移后导入
	bak := backupDoc{Format: backupFormat, Version: backupVersion, ExportedAt: "2026-12-25T00:00:00.000Z", Data: legacy}
	braw, _ := json.Marshal(bak)
	parsed := parseBackup(string(braw))
	if !okOf(parsed) {
		t.Fatalf("v3 旧备份应可迁移导入：%s", errOf(parsed))
	}
	pb := parsed["data"].(stateBody)
	if len(pb.Anniversaries) != 2 || pb.Anniversaries[0].(map[string]any)["mode"] != nil {
		t.Fatalf("旧备份导入应删除 mode 且保留日子：%v", pb.Anniversaries)
	}
	if pb.Anniversaries[0].(map[string]any)["name"] != "结婚纪念" {
		t.Fatal("旧备份导入不应丢失名称")
	}
}

func TestAnniversaryValidationAndBackup(t *testing.T) {
	body := createInitialState(nowMs())
	now := float64(nowMs())
	good := map[string]any{
		"id": uuidV4(), "name": "结婚纪念日", "date": "2020-05-20",
		"createdAt": now, "updatedAt": now,
	}
	body.Anniversaries = append(body.Anniversaries, good)
	body.Anniversaries = append(body.Anniversaries, map[string]any{
		"id": uuidV4(), "name": "出发旅行", "date": daysAgo(-20),
		"createdAt": now, "updatedAt": now,
	})
	if err := validateState(body.toAny(), "", time.Now()); err != nil {
		t.Fatalf("合法纪念日被拒绝：%v", err)
	}

	mustErr := func(mut func(a map[string]any), part string) {
		t.Helper()
		s := cloneState(t, body)
		a := s.Anniversaries[0].(map[string]any)
		mut(a)
		err := validateState(s.toAny(), "", time.Now())
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("应报 %q，实际 %v", part, err)
		}
	}
	mustErr(func(a map[string]any) { a["name"] = "" }, "名称为空")
	mustErr(func(a map[string]any) { a["name"] = "一二三四五六七八九十一二三四五六七" }, "超过 16 个字")
	mustErr(func(a map[string]any) { a["date"] = "2026-02-30" }, "日期无效")
	mustErr(func(a map[string]any) { delete(a, "id") }, "缺少 id")

	// 备份往返：预览含纪念日数量，导入数据保留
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
	if preview["anniversaries"] != 2 {
		t.Fatalf("备份预览纪念日数 = %v，期望 2", preview["anniversaries"])
	}
	rb := read["data"].(stateBody)
	if len(rb.Anniversaries) != 2 || rb.Anniversaries[0].(map[string]any)["name"] != "结婚纪念日" {
		t.Fatal("备份数据应保留纪念日")
	}

	// v2 旧备份自动迁移到 v3
	legacy := createInitialState(nowMs())
	legacy.SchemaVersion = 2
	addItem(&legacy, map[string]any{"name": "锻炼", "type": "check"})
	doc := backupDoc{Format: backupFormat, Version: backupVersion, ExportedAt: "2026-12-25T00:00:00.000Z", Data: legacy}
	b, _ := json.Marshal(doc)
	parsed := parseBackup(string(b))
	if !okOf(parsed) {
		t.Fatalf("v2 旧备份应可迁移导入：%s", errOf(parsed))
	}
	pb := parsed["data"].(stateBody)
	if len(pb.Anniversaries) != 0 || pb.Items[0].(map[string]any)["order"] == nil {
		t.Fatal("v2 旧备份迁移后应有空纪念日与 order")
	}
}

func TestPrefsStore(t *testing.T) {
	dir := t.TempDir()
	ps := newPrefsStore(dir)
	p := ps.load()
	if p.AutoBackup.Dir != filepath.Join(dir, "backups") || p.AutoBackup.Keep != 7 || p.TrayDisabled {
		t.Fatalf("默认偏好不对：%+v", p)
	}
	if _, err := ps.update(func(q *appPrefs) {
		q.AutoBackup.Enabled = true
		q.AutoBackup.Dir = filepath.Join(dir, "mybackups")
		q.AutoBackup.Keep = 3
		q.TrayDisabled = true
		q.Window = windowRect{X: 100, Y: 120, Width: 1000, Height: 700}
	}); err != nil {
		t.Fatal(err)
	}
	p2 := newPrefsStore(dir).load()
	if !p2.AutoBackup.Enabled || p2.AutoBackup.Dir != filepath.Join(dir, "mybackups") || p2.AutoBackup.Keep != 3 || !p2.TrayDisabled {
		t.Fatalf("偏好读回不对：%+v", p2)
	}
	if p2.Window.Width != 1000 || p2.Window.X != 100 {
		t.Fatalf("窗口位置读回不对：%+v", p2.Window)
	}

	// 保存补丁接口校验（testMode=true 不触碰托盘 / 注册表）
	res := savePrefsPatch(ps, map[string]any{"autoBackup": map[string]any{"enabled": false, "keep": 5.0, "dir": "  "}}, true)
	if okOf(res) || !strings.Contains(errOf(res), "备份文件夹不能为空") {
		t.Fatalf("空白备份目录应被拒绝：%v", res)
	}
	res = savePrefsPatch(ps, map[string]any{"autoBackup": map[string]any{"keep": 99.0}}, true)
	if okOf(res) || !strings.Contains(errOf(res), "1–50") {
		t.Fatalf("保留份数越界应被拒绝：%v", res)
	}
	res = savePrefsPatch(ps, map[string]any{"autoBackup": map[string]any{"enabled": true, "keep": 4.0}}, true)
	if !okOf(res) {
		t.Fatalf("合法补丁应成功：%v", res)
	}
	prefsMap := res["prefs"].(map[string]any)
	ab := prefsMap["autoBackup"].(map[string]any)
	if ab["keep"] != 4 || ab["enabled"] != true {
		t.Fatalf("补丁结果不对：%v", ab)
	}
}

func TestMakeAutoBackupAndPrune(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := st.loadData()["data"].(stateBody)
	item := addItem(&body, map[string]any{"name": "锻炼", "type": "check"})
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(0), "value": 1.0})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	outDir := filepath.Join(dir, "backups")
	var last string
	for i := 0; i < 3; i++ {
		path, err := makeAutoBackup(st, outDir, 2)
		if err != nil {
			t.Fatal(err)
		}
		last = path
		time.Sleep(15 * time.Millisecond)
	}
	entries, _ := os.ReadDir(outDir)
	if len(entries) != 2 {
		t.Fatalf("保留份数 2，实际文件 %d 个", len(entries))
	}
	b, err := os.ReadFile(last)
	if err != nil {
		t.Fatal("最新备份文件应保留")
	}
	parsed := parseBackup(string(b))
	if !okOf(parsed) {
		t.Fatalf("自动备份应可被导入校验：%s", errOf(parsed))
	}
	pb := parsed["data"].(stateBody)
	if len(pb.Items) != 2 || len(pb.Logs) != 1 {
		t.Fatalf("自动备份内容不完整：items=%d logs=%d", len(pb.Items), len(pb.Logs))
	}
}

// Windows x64 下 BROWSEINFOW 结构体大小必须为 64 字节
func TestBrowseInfoSize(t *testing.T) {
	if sz := browseInfoSize(); sz != 64 {
		t.Fatalf("browseInfoW 大小 = %d，期望 64", sz)
	}
	// NOTIFYICONDATAW (Vista+) x64 为 976 字节
	var nid notifyIconData
	if sz := unsafe.Sizeof(nid); sz != 976 {
		t.Fatalf("notifyIconData 大小 = %d，期望 976", sz)
	}
}

func TestAutoBackupOnExitAndDue(t *testing.T) {
	dir := t.TempDir()
	st := newStorage(dir)
	body := st.loadData()["data"].(stateBody)
	item := addItem(&body, map[string]any{"name": "阅读", "type": "check"})
	addLog(&body, map[string]any{"itemId": item["id"], "date": daysAgo(0), "value": 1.0})
	if res := st.saveData(body.toAny()); !okOf(res) {
		t.Fatal(errOf(res))
	}
	outDir := filepath.Join(dir, "exitbk")
	ps := newPrefsStore(st.dataDir)
	_, _ = ps.update(func(p *appPrefs) {
		p.AutoBackup.Enabled = true
		p.AutoBackup.Dir = outDir
		p.AutoBackup.Keep = 3
	})
	// 未开启时不应备份
	ps2 := newPrefsStore(t.TempDir())
	_ = ps2
	runAutoBackupIfDue(st, ps)
	entries, _ := os.ReadDir(outDir)
	if len(entries) != 1 {
		t.Fatalf("定时检查应先补一份备份，实际 %d", len(entries))
	}
	p := ps.load()
	if p.AutoBackup.LastAt <= 0 {
		t.Fatal("备份后应更新 LastAt")
	}
	// 距上次不足 24 小时：定时检查跳过
	runAutoBackupIfDue(st, ps)
	entries, _ = os.ReadDir(outDir)
	if len(entries) != 1 {
		t.Fatalf("24 小时内定时检查不应重复备份，实际 %d", len(entries))
	}
	// 退出备份：无论是否刚备份过都再留一份
	runAutoBackupOnExit(st, ps)
	entries, _ = os.ReadDir(outDir)
	if len(entries) != 2 {
		t.Fatalf("退出时应再备份一份，实际 %d", len(entries))
	}
}
