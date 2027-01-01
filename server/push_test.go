package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testPushUAKeys(t *testing.T) (uaKey *ecdh.PrivateKey, uaPub []byte, authSecret []byte) {
	t.Helper()
	uaKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uaPub = uaKey.PublicKey().Bytes()
	authSecret = make([]byte, 16)
	if _, err := rand.Read(authSecret); err != nil {
		t.Fatal(err)
	}
	return
}

func TestComputePushDue(t *testing.T) {
	loc := time.FixedZone("cst", 8*3600)
	// 2026-12-31 09:30:00 +08:00
	now := time.Date(2026, 12, 31, 9, 30, 0, 0, loc)
	bd1 := 1.0
	bd0 := 0.0
	doc := pushDoc{
		Items: []pushItem{
			{ID: "i1", Name: "喝水", Type: "check", Active: true, RemindTime: "09:00"},                 // 到点、未记录 → due
			{ID: "i2", Name: "体重", Type: "number", Active: true, RemindTime: "10:00"},                // 未到点 → 不 due
			{ID: "i3", Name: "跑步", Type: "check", Active: true, RemindTime: "08:00"},                 // 已记录 → 不 due
			{ID: "i4", Name: "停用", Type: "check", Active: false, RemindTime: "08:00"},                // 停用 → 不 due
			{ID: "i5", Name: "删除", Type: "check", Active: true, RemindTime: "08:00", DeletedAt: 123}, // 已删除 → 不 due
			{ID: "i6", Name: "账单", Type: "money", Active: true, RemindTime: "08:00"},                 // 非每日提醒类型 → 不 due
		},
		Logs: []pushLog{{ItemID: "i3", Date: "2026-12-31"}},
		Reminders: []pushReminder{
			{ID: "r1", Title: "牙医", Date: "2027-01-01", Time: "09:00", RemindBeforeDays: &bd1},             // 提前 1 天、当天 09:00 到点 → due
			{ID: "r2", Title: "交表", Date: "2027-01-01", Time: "14:00", RemindBeforeDays: &bd1},             // 提前 1 天但今天 14:00 才到点 → 不 due
			{ID: "r3", Title: "已办", Date: "2027-01-01", Time: "09:00", Done: true, RemindBeforeDays: &bd1}, // 已完成 → 不 due
			{ID: "r4", Title: "无时间事件", Date: "2026-12-31", Time: "", RemindBeforeDays: &bd0},               // 无时间且已过 9 点 → due
			{ID: "r5", Title: "默认零点事件", Date: "2026-12-31", Time: "00:00", RemindBeforeDays: &bd0},         // 默认 00:00 视为无具体时间：9 点后 → due
			{ID: "r6", Title: "到点事件", Date: "2026-12-31", Time: "15:00", RemindBeforeDays: &bd0},           // 今天 15:00 到点、现在 09:30 未到 → 不 due
		},
		Recurring: []pushRecurring{
			{ID: "b1", Name: "房租", Enabled: true, NextDate: "2027-01-03"},    // 默认提前 7 天 → 提醒期内 → due
			{ID: "b2", Name: "停用账单", Enabled: false, NextDate: "2027-01-01"}, // 未启用 → 不 due
			{ID: "b3", Name: "远期账单", Enabled: true, NextDate: "2027-03-01"},  // 不在提醒期 → 不 due
		},
	}

	due, day := computePushDue(doc, 480, 7, 1, true, true, now)
	if day != "2026-12-31" {
		t.Fatalf("day 不对: %s", day)
	}
	keys := map[string]string{}
	for _, d := range due {
		keys[d.Key] = d.Line
	}
	lineOf := func(prefix string) string {
		for _, d := range due {
			if d.Key == prefix || strings.HasPrefix(d.Key, prefix+":") {
				return d.Line
			}
		}
		return ""
	}
	for _, want := range []string{"daily:i1", "event:r1", "event:r4", "event:r5", "bill:b1"} {
		if !hasDueKey(due, want) {
			t.Errorf("缺少应推送项 %s（实际：%v）", want, keys)
		}
	}
	for _, not := range []string{"daily:i2", "daily:i3", "daily:i4", "daily:i5", "daily:i6", "event:r2", "event:r3", "event:r6", "bill:b2", "bill:b3"} {
		if hasDueKey(due, not) {
			t.Errorf("不该推送却出现 %s", not)
		}
	}
	if !strings.Contains(lineOf("daily:i1"), "每日 09:00") {
		t.Errorf("每日提醒文案不对: %q", lineOf("daily:i1"))
	}
	if !strings.Contains(lineOf("event:r1"), "还有 1 天") {
		t.Errorf("事件状态文案不对: %q", lineOf("event:r1"))
	}

	// 9 点之前：事件（无时间）与账单都不推，每日提醒按各自时间
	early := time.Date(2026, 12, 31, 8, 30, 0, 0, loc)
	dueEarly, _ := computePushDue(doc, 480, 7, 1, true, true, early)
	for _, d := range dueEarly {
		if strings.HasPrefix(d.Key, "event:") {
			t.Errorf("9 点前不应推事件（有具体时间的 r1 也要等 09:00）: %s", d.Key)
		}
		if strings.HasPrefix(d.Key, "bill:") {
			t.Errorf("9 点前不应推账单: %s", d.Key)
		}
	}
	// 8:30 时 "每日 08:00 的 i3" 已记录 → 不推；i1（09:00）未到 → 不推
	if len(dueEarly) != 0 {
		t.Errorf("8:30 不应有到期项: %v", dueEarly)
	}

	// 到点（r6：今天 15:00）：14:59 不推，15:00 到点后推
	beforeDue := time.Date(2026, 12, 31, 14, 59, 0, 0, loc)
	if dd, _ := computePushDue(doc, 480, 7, 1, true, true, beforeDue); hasDueKey(dd, "event:r6") {
		t.Errorf("14:59 不应推还没到点的 event:r6")
	}
	atDue := time.Date(2026, 12, 31, 15, 0, 0, 0, loc)
	ddAt15, _ := computePushDue(doc, 480, 7, 1, true, true, atDue)
	if !hasDueKey(ddAt15, "event:r6") {
		t.Errorf("15:00 到点应推 event:r6：%v", ddAt15)
	}

	// 前一天：提前 1 天的事件尚未进入提醒期（账单提前 7 天，仍在提醒期内属正常）
	prev := time.Date(2026, 12, 30, 9, 30, 0, 0, loc)
	duePrev, _ := computePushDue(doc, 480, 7, 1, true, true, prev)
	for _, k := range []string{"event:r1", "event:r2", "event:r3", "bill:b3"} {
		if hasDueKey(duePrev, k) {
			t.Errorf("前一天不应推 %s", k)
		}
	}

	// 同日改了提醒时间（15:00 → 16:30）：去重键必须变化，16:30 到点后才能再次推送
	docLater := doc
	docLater.Reminders = []pushReminder{
		{ID: "r6", Title: "到点事件", Date: "2026-12-31", Time: "16:30", RemindBeforeDays: &bd0},
	}
	dueLater, _ := computePushDue(docLater, 480, 7, 1, true, true, time.Date(2026, 12, 31, 16, 30, 0, 0, loc))
	if !hasDueKey(dueLater, "event:r6") {
		t.Fatalf("改到 16:30 后到点应 due：%v", dueLater)
	}
	keyOf := func(ds []pushDue, prefix string) string {
		for _, d := range ds {
			if d.Key == prefix || strings.HasPrefix(d.Key, prefix+":") {
				return d.Key
			}
		}
		return ""
	}
	kOld := keyOf(ddAt15, "event:r6")
	kNew := keyOf(dueLater, "event:r6")
	if kOld == "" || kNew == "" || kOld == kNew {
		t.Fatalf("改时间后去重键应变化：old=%q new=%q", kOld, kNew)
	}
}

func TestComputePushDueRemindSwitches(t *testing.T) {
	loc := time.FixedZone("cst", 8*3600)
	now := time.Date(2026, 12, 31, 9, 30, 0, 0, loc)
	bd0 := 0.0
	doc := pushDoc{
		Items:     []pushItem{{ID: "i1", Name: "喝水", Type: "check", Active: true, RemindTime: "09:00"}},
		Reminders: []pushReminder{{ID: "r1", Title: "牙医", Date: "2026-12-31", Time: "09:00", RemindBeforeDays: &bd0}},
		Recurring: []pushRecurring{{ID: "b1", Name: "房租", Enabled: true, NextDate: "2026-12-31"}},
	}
	keysOf := func(ds []pushDue) []string {
		out := make([]string, 0, len(ds))
		for _, d := range ds {
			out = append(out, strings.SplitN(d.Key, ":", 2)[0])
		}
		return out
	}
	// 默认两个总开关都开：三类都推
	all, _ := computePushDue(doc, 480, 7, 1, true, true, now)
	if got := strings.Join(keysOf(all), ","); got != "daily,event,bill" {
		t.Fatalf("默认应推三类，实际 %s", got)
	}
	// 关闭事项提醒：事件与每日都不推，只剩账单
	noItem, _ := computePushDue(doc, 480, 7, 1, true, false, now)
	if got := strings.Join(keysOf(noItem), ","); got != "bill" {
		t.Fatalf("关闭事项提醒后应只剩 bill，实际 %s", got)
	}
	// 关闭周期账单提醒：账单不推，事项照常
	noBill, _ := computePushDue(doc, 480, 7, 1, false, true, now)
	if got := strings.Join(keysOf(noBill), ","); got != "daily,event" {
		t.Fatalf("关闭周期账单提醒后应只剩 daily,event，实际 %s", got)
	}
	// 两个都关：什么都不推
	none, _ := computePushDue(doc, 480, 7, 1, false, false, now)
	if len(none) != 0 {
		t.Fatalf("两个总开关都关不应推送：%v", none)
	}
}

func TestPushSubscribeAPI(t *testing.T) {
	srv, app := newTestServer(t)
	reg := registerUser(t, srv, "pushuser", "pushuser@example.com")
	token, _ := reg["access"].(string)
	if token == "" {
		t.Fatalf("注册未返回 access token: %v", reg)
	}

	// 1) 取 VAPID 公钥
	st, r := doReq(t, srv, "GET", "/api/push/key", "", nil)
	if st != 200 || r["ok"] != true {
		t.Fatalf("push/key: %d %v", st, r)
	}
	key, _ := r["key"].(string)
	if pub, err := b64uDec(key); err != nil || len(pub) != 65 {
		t.Fatalf("VAPID 公钥无效: %q", key)
	}
	// 密钥应持久化到 app_kv（重启后不变）
	vk1, _ := app.ensureVAPID()
	app.vapid = nil
	vk2, _ := app.ensureVAPID()
	if vk1.pubB64() != vk2.pubB64() {
		t.Fatalf("VAPID 密钥未持久化")
	}

	// 2) 订阅
	_, uaPub, authSecret := testPushUAKeys(t)
	ep := "https://web.push.apple.com/abc123def456"
	body := map[string]any{
		"endpoint": ep,
		"keys":     map[string]any{"p256dh": b64uEnc(uaPub), "auth": b64uEnc(authSecret)},
		"tzOffset": 480, "billDays": 7, "eventDays": 1, "ua": "iPhone",
		"billRemind": false, "itemRemind": true,
	}
	st, r = doReq(t, srv, "POST", "/api/push/subscribe", token, body)
	if st != 200 || r["ok"] != true {
		t.Fatalf("subscribe: %d %v", st, r)
	}
	// 提醒总开关随订阅保存（账单提醒关、事项提醒开）
	subs0, _ := app.userPushSubs(mustUID(t, reg))
	if len(subs0) != 1 || subs0[0].BillRemind || !subs0[0].ItemRemind {
		t.Fatalf("订阅应保存提醒总开关（bill=false item=true）: %+v", subs0)
	}
	// 3) 状态
	st, r = doReq(t, srv, "GET", "/api/push/status", token, nil)
	if st != 200 || r["ok"] != true {
		t.Fatalf("status: %d %v", st, r)
	}
	eps, _ := r["endpoints"].([]any)
	if len(eps) != 1 || eps[0] != ep {
		t.Fatalf("status endpoints 不对: %v", r)
	}

	// 非法端点 / 非法密钥应被拒
	bad := map[string]any{"endpoint": "https://evil.example.com/x", "keys": map[string]any{"p256dh": b64uEnc(uaPub), "auth": b64uEnc(authSecret)}}
	if st, _ := doReq(t, srv, "POST", "/api/push/subscribe", token, bad); st != 400 {
		t.Fatalf("非法端点应 400，得到 %d", st)
	}
	bad = map[string]any{"endpoint": ep, "keys": map[string]any{"p256dh": "not-a-key", "auth": b64uEnc(authSecret)}}
	if st, _ := doReq(t, srv, "POST", "/api/push/subscribe", token, bad); st != 400 {
		t.Fatalf("非法密钥应 400，得到 %d", st)
	}
	// 未登录不能订阅
	if st, _ := doReq(t, srv, "POST", "/api/push/subscribe", "", body); st != 401 {
		t.Fatalf("未登录订阅应 401，得到 %d", st)
	}

	// 4) 同一端点重复订阅是更新而非新增
	st, _ = doReq(t, srv, "POST", "/api/push/subscribe", token, body)
	if st != 200 {
		t.Fatalf("重复订阅失败: %d", st)
	}
	st, r = doReq(t, srv, "GET", "/api/push/status", token, nil)
	if cnt, _ := r["count"].(float64); cnt != 1 {
		t.Fatalf("重复订阅后数量应为 1: %v", r)
	}

	// 5) 退出登录后该设备订阅被清理（logout 传 refreshToken）
	refresh, _ := reg["refresh"].(string)
	st, _ = doReq(t, srv, "POST", "/api/auth/logout", "", map[string]any{"refreshToken": refresh})
	if st != 200 {
		t.Fatalf("logout: %d", st)
	}
	subs, _ := app.userPushSubs(mustUID(t, reg))
	if len(subs) != 0 {
		t.Fatalf("退出登录后订阅未清理: %d", len(subs))
	}
}

func hasDueKey(due []pushDue, key string) bool {
	for _, d := range due {
		if d.Key == key || strings.HasPrefix(d.Key, key+":") {
			return true
		}
	}
	return false
}

func mustUID(t *testing.T, reg map[string]any) string {
	t.Helper()
	u, _ := reg["user"].(map[string]any)
	id, _ := u["id"].(string)
	if id == "" {
		t.Fatalf("注册结果缺 user.id: %v", reg)
	}
	return id
}

// 端到端：真实数据 → 调度 → 发到本地假推送服务 → 解密校验 → 去重
func TestPushForUserEndToEnd(t *testing.T) {
	srv, app := newTestServer(t)
	reg := registerUser(t, srv, "pushsched", "pushsched@example.com")
	uid := mustUID(t, reg)

	// 本地假推送服务（自签 TLS，httptest 客户端信任）
	uaKey, uaPub, authSecret := testPushUAKeys(t)
	var mu sync.Mutex
	var received []struct {
		auth string
		body []byte
	}
	var pushStatus int32 = http.StatusCreated // 之后可改为 410 模拟订阅失效
	pushSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, struct {
			auth string
			body []byte
		}{r.Header.Get("Authorization"), b})
		mu.Unlock()
		w.WriteHeader(int(atomic.LoadInt32(&pushStatus)))
	}))
	defer pushSrv.Close()

	// 直接写入订阅（endpoint 用本地 TLS 地址，绕过域名白名单；白名单只在订阅 API 校验）
	now := nowMs()
	if _, err := app.db.Exec(`INSERT INTO push_subscriptions(endpoint,user_id,device_id,p256dh,auth,tz_offset,bill_days,event_days,ua,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		pushSrv.URL+"/push/token1", uid, "dev1", b64uEnc(uaPub), b64uEnc(authSecret), 480, 7, 1, "test", now, now); err != nil {
		t.Fatalf("insert sub: %v", err)
	}

	// 云端数据：一个每日 09:00 的打卡事项 + 一个进入提醒期的账单
	doc := map[string]any{
		"schemaVersion": 1,
		"items": []any{
			map[string]any{"id": "i1", "name": "喝水", "type": "check", "active": true, "remindTime": "09:00", "unit": "", "order": 1, "createdAt": now, "updatedAt": now},
		},
		"categories":    []any{},
		"logs":          []any{},
		"anniversaries": []any{},
		"recurring": []any{
			map[string]any{"id": "b1", "name": "房租", "enabled": true, "nextDate": "2027-01-03", "amount": 100, "cycle": "monthly", "day": 3, "remindBeforeDays": 7, "createdAt": now, "updatedAt": now},
		},
		"reminders": []any{
			// 事件 777：今天 14:00 到点（09:10 时还没到点，不推）
			map[string]any{"id": "e777", "title": "777", "date": "2026-12-31", "time": "14:00", "done": false, "remindBeforeDays": 0, "createdAt": now, "updatedAt": now},
		},
	}
	raw, _ := json.Marshal(doc)
	if _, err := app.db.Exec("INSERT INTO sync_docs(user_id,revision,data_json,updated_at,size_bytes) VALUES(?,?,?,?,?)", uid, 1, string(raw), now, len(raw)); err != nil {
		t.Fatalf("insert doc: %v", err)
	}

	app.pushHTTP = pushSrv.Client()
	loc := time.FixedZone("cst", 8*3600)
	at := time.Date(2026, 12, 31, 9, 10, 0, 0, loc) // 09:10：到点 & 已过 9 点

	app.pushForUser(uid, at)
	mu.Lock()
	n1 := len(received)
	var gotAuth string
	var gotBody []byte
	if n1 > 0 {
		gotAuth = received[0].auth
		gotBody = received[0].body
	}
	mu.Unlock()
	if n1 != 1 {
		t.Fatalf("应推送 1 条，实际 %d", n1)
	}
	if !strings.HasPrefix(gotAuth, "vAPID t=") {
		t.Fatalf("缺少 VAPID 鉴权头: %q", gotAuth)
	}
	plain, err := decryptPushPayloadForTest(gotBody, uaKey, uaPub, authSecret)
	if err != nil {
		t.Fatalf("解密推送内容失败: %v", err)
	}
	var note pushNotification
	if err := json.Unmarshal(plain, &note); err != nil {
		t.Fatalf("推送内容不是 JSON: %s", plain)
	}
	if note.Title != "今天有 2 项待办" || !strings.Contains(note.Body, "喝水") || !strings.Contains(note.Body, "房租") {
		t.Fatalf("推送内容不对: %+v", note)
	}
	if strings.Contains(note.Title, "BoLog") || strings.Contains(note.Body, "今天有") {
		t.Fatalf("标题不应再带 BoLog（iOS 会追加 from BoLog），汇总行也不应重复进正文: %+v", note)
	}

	// 同一时刻再跑：去重，不重复推送
	app.pushForUser(uid, at)
	mu.Lock()
	n2 := len(received)
	mu.Unlock()
	if n2 != 1 {
		t.Fatalf("重复调度应去重（仍为 1 条），实际 %d", n2)
	}

	// 14:05：事件 777 到点 → 推送
	lastPlain := func() string {
		mu.Lock()
		b := received[len(received)-1].body
		mu.Unlock()
		p, err := decryptPushPayloadForTest(b, uaKey, uaPub, authSecret)
		if err != nil {
			t.Fatalf("解密失败: %v", err)
		}
		return string(p)
	}
	at1405 := time.Date(2026, 12, 31, 14, 5, 0, 0, loc)
	app.pushForUser(uid, at1405)
	mu.Lock()
	n3 := len(received)
	mu.Unlock()
	if n3 != 2 {
		t.Fatalf("14:05 事件到点应推 1 条，累计应为 2，实际 %d", n3)
	}
	if p := lastPlain(); !strings.Contains(p, "777") {
		t.Fatalf("到点推送应包含 777: %s", p)
	}
	// 同一时刻重跑：去重
	app.pushForUser(uid, at1405)
	mu.Lock()
	if len(received) != 2 {
		t.Fatalf("14:05 重复调度应去重，实际累计 %d", len(received))
	}
	mu.Unlock()

	// 同一天把 777 的时间改到 15:00（模拟用户改提醒时间）→ 15:05 应能再次推送
	var docMap map[string]any
	if err := json.Unmarshal(raw, &docMap); err != nil {
		t.Fatalf("unmarshal doc: %v", err)
	}
	docMap["reminders"].([]any)[0].(map[string]any)["time"] = "15:00"
	raw2, _ := json.Marshal(docMap)
	if _, err := app.db.Exec("UPDATE sync_docs SET data_json=?, updated_at=? WHERE user_id=?", string(raw2), nowMs(), uid); err != nil {
		t.Fatalf("update doc: %v", err)
	}
	app.pushForUser(uid, time.Date(2026, 12, 31, 15, 5, 0, 0, loc))
	mu.Lock()
	n4 := len(received)
	mu.Unlock()
	if n4 != 3 {
		t.Fatalf("改提醒时间后当天到点应重新推送，累计应为 3，实际 %d", n4)
	}
	if p := lastPlain(); !strings.Contains(p, "777") {
		t.Fatalf("改时间后的推送应包含 777: %s", p)
	}

	// 次日 09:05：每日提醒未记录 → 再推；账单在提醒期 → 也再推（新的一天）
	nextDay := time.Date(2027, 1, 1, 9, 5, 0, 0, loc)
	app.pushForUser(uid, nextDay)
	mu.Lock()
	n5 := len(received)
	mu.Unlock()
	if n5 != 4 {
		t.Fatalf("次日应再推 1 条，实际累计 %d", n5)
	}

	// 410 Gone：推送服务告知订阅已失效 → 订阅被清理
	atomic.StoreInt32(&pushStatus, http.StatusGone)
	nextDay2 := time.Date(2027, 1, 2, 9, 20, 0, 0, loc)
	app.pushForUser(uid, nextDay2)
	subs, _ := app.userPushSubs(uid)
	if len(subs) != 0 {
		t.Fatalf("推送 410 后订阅应被清理，剩余 %d", len(subs))
	}
}

// 测试通知接口：立即发送 + delay 延迟发送（iOS 前台不弹横幅，需切后台再验证）
func TestPushTestDelayAPI(t *testing.T) {
	srv, app := newTestServer(t)
	reg := registerUser(t, srv, "pushdelay", "pushdelay@example.com")
	uid := mustUID(t, reg)
	token, _ := reg["access"].(string)

	uaKey, uaPub, authSecret := testPushUAKeys(t)
	var mu sync.Mutex
	var received []struct {
		auth string
		body []byte
	}
	pushSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, struct {
			auth string
			body []byte
		}{r.Header.Get("Authorization"), b})
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer pushSrv.Close()

	now := nowMs()
	if _, err := app.db.Exec(`INSERT INTO push_subscriptions(endpoint,user_id,device_id,p256dh,auth,tz_offset,bill_days,event_days,ua,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		pushSrv.URL+"/push/t1", uid, "dev1", b64uEnc(uaPub), b64uEnc(authSecret), 480, 7, 1, "test", now, now); err != nil {
		t.Fatalf("insert sub: %v", err)
	}
	app.pushHTTP = pushSrv.Client()

	// 1) 不带 delay：同步发送
	st, r := doReq(t, srv, "POST", "/api/push/test", token, nil)
	if st != 200 || r["ok"] != true {
		t.Fatalf("push/test 立即发送: %d %v", st, r)
	}
	mu.Lock()
	n1 := len(received)
	mu.Unlock()
	if n1 != 1 {
		t.Fatalf("立即发送应收到 1 条，实际 %d", n1)
	}

	// 2) delay=1：先返回 scheduled，延迟后真正发出
	st, r = doReq(t, srv, "POST", "/api/push/test", token, map[string]any{"delay": 1})
	if st != 200 || r["ok"] != true || r["scheduled"] != float64(1) {
		t.Fatalf("延迟测试接口返回不对: %d %v", st, r)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("延迟测试通知未发出，累计 %d 条", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	gotBody := received[1].body
	mu.Unlock()
	plain, err := decryptPushPayloadForTest(gotBody, uaKey, uaPub, authSecret)
	if err != nil {
		t.Fatalf("延迟测试通知解密失败: %v", err)
	}
	var note pushNotification
	if err := json.Unmarshal(plain, &note); err != nil || note.Title != "通知测试" {
		t.Fatalf("延迟测试通知内容不对: %s (%v)", plain, err)
	}

	// 3) delay 过大被限制在 30 秒内（只校验返回，不等待）
	st, r = doReq(t, srv, "POST", "/api/push/test", token, map[string]any{"delay": 999})
	if st != 200 || r["scheduled"] != float64(30) {
		t.Fatalf("delay 应被限制为 30: %d %v", st, r)
	}
}
