package main

import (
	"crypto/ecdh"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

/**
 * Web Push 订阅、接口与提醒调度。
 *
 * 设计：
 * - VAPID 密钥对：优先取环境变量 BOLOG_VAPID_PUBLIC_KEY / BOLOG_VAPID_PRIVATE_KEY；
 *   未配置时首次使用自动生成并保存到 app_kv 表（同一份密钥长期有效，订阅才不会失效）。
 * - 订阅（push_subscriptions）：按端点去重，记录用户、设备、时区偏移（分钟）、提醒默认提前天数，
 *   以及「事项提醒」「周期账单提醒」两个总开关（对应设置 → 提醒，默认开启）。
 *   用户退出登录 / 吊销设备 / 注销账号时，对应订阅一并删除。
 * - 调度（startPushLoop）：每 ~20 秒检查一次；对每个订阅按其本地时区判断消息是否到点：
 *     每日时间点提醒：remindTime 到点且当天未记录 → 推
 *     事件提醒：进入提醒期且到点（有具体时间等时间到；没时间则 9:00 之后）→ 推
 *     周期账单：进入提醒期且 9:00 之后 → 推
 *   事项提醒总开关关闭 → 每日提醒与事件提醒都不推；周期账单提醒总开关关闭 → 周期账单不推。
 *   同一个端点 + 当天 + 同一条目只推一次（push_sent 去重）；条目的提醒时间 / 日期 / 提前天数变化后
 *   去重键随之变化，当天到点可重新推送（与前端修改提醒时清 lastNotifiedDate 对齐）。
 */

const (
	pushKVAPIDPub  = "vapid_pub"
	pushKVAPIDPriv = "vapid_priv"
	vapidPushTTL   = 86400
	pushMaxFail    = 8 // 连续失败次数达到后删除订阅
)

func (a *App) vapidSubject() string {
	s := strings.TrimSpace(a.cfg.VAPIDSub)
	if s == "" {
		return "mailto:admin@bobobo.cyou"
	}
	if strings.HasPrefix(s, "mailto:") || strings.HasPrefix(s, "https://") {
		return s
	}
	return "mailto:" + s
}

/** 取 VAPID 密钥：环境变量 > 数据库 > 自动生成并保存 */
func (a *App) ensureVAPID() (*vapidKeys, error) {
	a.pushMu.Lock()
	defer a.pushMu.Unlock()
	if a.vapid != nil {
		return a.vapid, nil
	}
	if pub, priv := strings.TrimSpace(a.cfg.VAPIDPublic), strings.TrimSpace(a.cfg.VAPIDPrivate); pub != "" && priv != "" {
		vk, err := parseVAPIDKeys(pub, priv)
		if err != nil {
			return nil, err
		}
		a.vapid = vk
		return vk, nil
	}
	var pub, priv string
	_ = a.db.QueryRow("SELECT v FROM app_kv WHERE k=?", pushKVAPIDPub).Scan(&pub)
	_ = a.db.QueryRow("SELECT v FROM app_kv WHERE k=?", pushKVAPIDPriv).Scan(&priv)
	if pub != "" && priv != "" {
		if vk, err := parseVAPIDKeys(pub, priv); err == nil {
			a.vapid = vk
			return vk, nil
		}
	}
	vk, err := generateVAPIDKeys()
	if err != nil {
		return nil, err
	}
	for k, v := range map[string]string{pushKVAPIDPub: vk.pubB64(), pushKVAPIDPriv: vk.privB64()} {
		if _, err := a.db.Exec("INSERT INTO app_kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", k, v); err != nil {
			return nil, err
		}
	}
	a.vapid = vk
	return vk, nil
}

/** 推送端点必须是主流推送服务的 HTTPS 地址（防止订阅接口被用来向任意地址发请求） */
func validPushEndpoint(ep string) bool {
	if len(ep) < 12 || len(ep) > 2048 {
		return false
	}
	u, err := url.Parse(ep)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, d := range []string{"push.apple.com", "googleapis.com", "mozilla.com", "microsoft.com", "notify.windows.com", "windows.com"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

func validPushKeys(p256dh, auth string) bool {
	pb, err := b64uDec(p256dh)
	if err != nil || len(pb) != 65 || pb[0] != 4 {
		return false
	}
	ab, err := b64uDec(auth)
	if err != nil || len(ab) != 16 {
		return false
	}
	_, err = ecdh.P256().NewPublicKey(pb)
	return err == nil
}

// ---------- handlers ----------

func (a *App) hPushKey(w http.ResponseWriter, r *http.Request) {
	vk, err := a.ensureVAPID()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PUSH_UNAVAILABLE", "推送服务暂不可用")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": vk.pubB64()})
}

type pushSubscribeReq struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	TZOffset   *int   `json:"tzOffset"`
	BillDays   *int   `json:"billDays"`
	EventDays  *int   `json:"eventDays"`
	BillRemind *bool  `json:"billRemind"`
	ItemRemind *bool  `json:"itemRemind"`
	UA         string `json:"ua"`
}

func (a *App) hPushSubscribe(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req pushSubscribeReq
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	ep := strings.TrimSpace(req.Endpoint)
	if !validPushEndpoint(ep) || !validPushKeys(strings.TrimSpace(req.Keys.P256dh), strings.TrimSpace(req.Keys.Auth)) {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "订阅信息无效")
		return
	}
	if !a.allow("pushsub:"+info.UID, 30, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作过于频繁，请稍后再试")
		return
	}
	tz := 480
	if req.TZOffset != nil && *req.TZOffset >= -720 && *req.TZOffset <= 840 {
		tz = *req.TZOffset
	}
	billDays, eventDays := 7, 1
	if req.BillDays != nil && *req.BillDays >= 0 && *req.BillDays <= 365 {
		billDays = *req.BillDays
	}
	if req.EventDays != nil && *req.EventDays >= 0 && *req.EventDays <= 365 {
		eventDays = *req.EventDays
	}
	billRemind, itemRemind := true, true
	if req.BillRemind != nil {
		billRemind = *req.BillRemind
	}
	if req.ItemRemind != nil {
		itemRemind = *req.ItemRemind
	}
	now := nowMs()
	_, err := a.db.Exec(`INSERT INTO push_subscriptions(endpoint,user_id,device_id,p256dh,auth,tz_offset,bill_days,event_days,bill_remind,item_remind,ua,created_at,updated_at,fail_count,last_ok_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,0,0)
		ON CONFLICT(endpoint) DO UPDATE SET user_id=excluded.user_id, device_id=excluded.device_id, p256dh=excluded.p256dh, auth=excluded.auth,
			tz_offset=excluded.tz_offset, bill_days=excluded.bill_days, event_days=excluded.event_days, bill_remind=excluded.bill_remind, item_remind=excluded.item_remind, ua=excluded.ua, updated_at=excluded.updated_at, fail_count=0`,
		ep, info.UID, info.DeviceID, strings.TrimSpace(req.Keys.P256dh), strings.TrimSpace(req.Keys.Auth), tz, billDays, eventDays, boolInt(billRemind), boolInt(itemRemind), trimRunes(strings.TrimSpace(req.UA), 200), now, now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存订阅失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) hPushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(w, r, 16<<10, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "请求格式错误")
		return
	}
	if ep := strings.TrimSpace(req.Endpoint); ep != "" {
		if _, err := a.db.Exec("DELETE FROM push_subscriptions WHERE endpoint=? AND user_id=?", ep, info.UID); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", "操作失败，请稍后再试")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) hPushStatus(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	subs, err := a.userPushSubs(info.UID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取失败")
		return
	}
	eps := make([]string, 0, len(subs))
	for _, s := range subs {
		eps = append(eps, s.Endpoint)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "endpoints": eps, "count": len(eps)})
}

func (a *App) hPushTest(w http.ResponseWriter, r *http.Request) {
	info, ok := a.requireAuth(w, r)
	if !ok {
		return
	}
	if !a.allow("pushtest:"+info.UID, 10, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, "RATE_LIMIT", "操作过于频繁，请稍后再试")
		return
	}
	subs, err := a.userPushSubs(info.UID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "读取失败")
		return
	}
	if len(subs) == 0 {
		writeErr(w, http.StatusBadRequest, "NO_SUBSCRIPTION", "还没有开启通知")
		return
	}
	payload, _ := json.Marshal(pushNotification{
		Title: "通知测试",
		Body:  "通知已开启，到期提醒将以此方式送达。",
		Tag:   "bolog-test",
		URL:   "./",
	})
	// 可选延迟发送（0-30 秒）：iOS 在页面处于前台时不显示通知横幅，
	// 前端据此让用户先回到桌面/锁屏，几秒后再由服务端发出，验证后台送达。
	var body struct {
		Delay int `json:"delay"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Delay < 0 {
		body.Delay = 0
	}
	if body.Delay > 30 {
		body.Delay = 30
	}
	if body.Delay > 0 {
		delay := body.Delay
		go func() {
			time.Sleep(time.Duration(delay) * time.Second)
			sum := a.sendToSubs(subs, payload)
			log.Printf("[push] 测试通知延迟 %ds 发送：sent=%d failed=%d", delay, sum.Sent, sum.Failed)
		}()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scheduled": delay})
		return
	}
	sum := a.sendToSubs(subs, payload)
	if sum.Sent == 0 {
		writeErr(w, http.StatusBadGateway, "PUSH_FAILED", "测试通知发送失败，请稍后再试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sent": sum.Sent, "failed": sum.Failed})
}

// ---------- 订阅读取与发送 ----------

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

type pushSubRow struct {
	Endpoint   string
	P256dh     string
	Auth       string
	TZOffset   int
	BillDays   int
	EventDays  int
	BillRemind bool
	ItemRemind bool
}

func (a *App) userPushSubs(uid string) ([]pushSubRow, error) {
	rows, err := a.db.Query("SELECT endpoint,p256dh,auth,tz_offset,bill_days,event_days,bill_remind,item_remind FROM push_subscriptions WHERE user_id=?", uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pushSubRow
	for rows.Next() {
		var s pushSubRow
		var br, ir int
		if err := rows.Scan(&s.Endpoint, &s.P256dh, &s.Auth, &s.TZOffset, &s.BillDays, &s.EventDays, &br, &ir); err != nil {
			return nil, err
		}
		s.BillRemind = br != 0
		s.ItemRemind = ir != 0
		out = append(out, s)
	}
	return out, rows.Err()
}

type pushSendSummary struct {
	Sent   int `json:"sent"`
	Failed int `json:"failed"`
}

func (a *App) pushClient() *http.Client {
	if a.pushHTTP != nil {
		return a.pushHTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

/** 向一组订阅发送同一条消息；404/410 或连续失败的订阅会被清理 */
func (a *App) sendToSubs(subs []pushSubRow, payload []byte) pushSendSummary {
	var sum pushSendSummary
	vk, err := a.ensureVAPID()
	if err != nil {
		log.Printf("[push] vapid 初始化失败: %v", err)
		return sum
	}
	client := a.pushClient()
	subject := a.vapidSubject()
	now := time.Now()
	for _, s := range subs {
		res := sendWebPush(client, pushSubscription{Endpoint: s.Endpoint, P256dh: s.P256dh, Auth: s.Auth}, payload, vk, subject, vapidPushTTL, now)
		if res.Err == "" {
			sum.Sent++
			_, _ = a.db.Exec("UPDATE push_subscriptions SET last_ok_at=?, fail_count=0 WHERE endpoint=?", nowMs(), s.Endpoint)
			continue
		}
		sum.Failed++
		log.Printf("[push] 发送失败 %s: %s", pushEndpointShort(s.Endpoint), res.Err)
		if res.Gone {
			_, _ = a.db.Exec("DELETE FROM push_subscriptions WHERE endpoint=?", s.Endpoint)
			continue
		}
		_, _ = a.db.Exec("UPDATE push_subscriptions SET fail_count=fail_count+1 WHERE endpoint=?", s.Endpoint)
		_, _ = a.db.Exec("DELETE FROM push_subscriptions WHERE endpoint=? AND fail_count>=?", s.Endpoint, pushMaxFail)
	}
	return sum
}

func pushEndpointShort(ep string) string {
	if len(ep) <= 48 {
		return ep
	}
	return ep[:24] + "…" + ep[len(ep)-20:]
}

// ---------- 提醒判定（与服务端同步数据对齐前端 reminders.js 语义） ----------

type pushNotification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag"`
	URL   string `json:"url,omitempty"`
}

type pushDue struct {
	Key  string
	Line string
}

type pushDoc struct {
	Items     []pushItem      `json:"items"`
	Logs      []pushLog       `json:"logs"`
	Recurring []pushRecurring `json:"recurring"`
	Reminders []pushReminder  `json:"reminders"`
}

type pushItem struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Type       string  `json:"type"`
	Active     bool    `json:"active"`
	RemindTime string  `json:"remindTime"`
	DeletedAt  float64 `json:"deletedAt"`
}

type pushLog struct {
	ItemID string `json:"itemId"`
	Date   string `json:"date"`
}

type pushRecurring struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Enabled          bool     `json:"enabled"`
	NextDate         string   `json:"nextDate"`
	RemindBeforeDays *float64 `json:"remindBeforeDays"`
}

type pushReminder struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Date             string   `json:"date"`
	Time             string   `json:"time"`
	Done             bool     `json:"done"`
	RemindBeforeDays *float64 `json:"remindBeforeDays"`
}

func parseDateYMD(s string) (int, int, int, bool) {
	t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return 0, 0, 0, false
	}
	return t.Year(), int(t.Month()), t.Day(), true
}

func parseHHMM(s string) (int, int, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, false
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	mi := int(s[3]-'0')*10 + int(s[4]-'0')
	if s[0] < '0' || s[0] > '9' || s[1] < '0' || s[1] > '9' || s[3] < '0' || s[3] > '9' || s[4] < '0' || s[4] > '9' {
		return 0, 0, false
	}
	if h > 23 || mi > 59 {
		return 0, 0, false
	}
	return h, mi, true
}

func normHHMM(s string) string {
	h, mi, ok := parseHHMM(s)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", h, mi)
}

func timeToMinutes(s string) (int, bool) {
	h, mi, ok := parseHHMM(s)
	if !ok {
		return 0, false
	}
	return h*60 + mi, true
}

func effectiveBeforeDays(v *float64, fallback int) int {
	if v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 {
		return int(math.Floor(*v))
	}
	return fallback
}

func daysBetween(from, to string) (int, bool) {
	ay, am, ad, ok1 := parseDateYMD(from)
	by, bm, bd, ok2 := parseDateYMD(to)
	if !ok1 || !ok2 {
		return 0, false
	}
	ua := time.Date(ay, time.Month(am), ad, 0, 0, 0, 0, time.UTC).UnixMilli()
	ub := time.Date(by, time.Month(bm), bd, 0, 0, 0, 0, time.UTC).UnixMilli()
	return int(math.Round(float64(ub-ua) / 86400000.0)), true
}

/** 提前 N 天提醒的起点：目标日 - N 天的同一时刻（没填时间按当天 00:00） */
func reminderStartMs(target string, beforeDays int, timeStr string, loc *time.Location) (int64, bool) {
	y, m, d, ok := parseDateYMD(target)
	if !ok {
		return 0, false
	}
	hh, mm := 0, 0
	if h, mi, ok2 := parseHHMM(timeStr); ok2 {
		hh, mm = h, mi
	}
	return time.Date(y, time.Month(m), d-beforeDays, hh, mm, 0, 0, loc).UnixMilli(), true
}

func pushStatusText(target, today, timeStr string) string {
	diff, ok := daysBetween(today, target)
	if !ok {
		return ""
	}
	if diff > 0 {
		return fmt.Sprintf("还有 %d 天", diff)
	}
	if diff == 0 {
		if ft := normHHMM(timeStr); ft != "" {
			return "今天 " + ft
		}
		return "今天到期"
	}
	return fmt.Sprintf("已过 %d 天", -diff)
}

/**
 * 计算某个订阅此刻应推送的条目（对应前端 collectPopupDue 的语义 + 推送场景的防打扰规则）：
 * - 每日提醒：到点且当天未记录
 * - 事件：进入提醒期；有具体时间到点后推，无时间当天 9:00 后推
 * - 周期账单：进入提醒期；当天 9:00 后推
 */
func computePushDue(doc pushDoc, tzOffset, billDays, eventDays int, billRemind, itemRemind bool, now time.Time) ([]pushDue, string) {
	loc := time.FixedZone("local", tzOffset*60)
	nowLocal := now.In(loc)
	today := nowLocal.Format("2006-01-02")
	nowMin := nowLocal.Hour()*60 + nowLocal.Minute()
	nowMs := now.UnixMilli()
	const morningMin = 9 * 60

	hasLog := map[string]bool{}
	for _, l := range doc.Logs {
		if l.ItemID != "" && l.Date != "" {
			hasLog[l.ItemID+"|"+l.Date] = true
		}
	}
	var due []pushDue

	// 每日时间点提醒（受「事项提醒」总开关控制）
	if itemRemind {
		for _, it := range doc.Items {
			if it.DeletedAt != 0 || !it.Active || (it.Type != "check" && it.Type != "number") {
				continue
			}
			t, ok := timeToMinutes(it.RemindTime)
			if !ok || nowMin < t || hasLog[it.ID+"|"+today] {
				continue
			}
			name := it.Name
			if name == "" {
				name = "提醒"
			}
			due = append(due, pushDue{Key: "daily:" + it.ID + ":" + normHHMM(it.RemindTime), Line: name + " · 每日 " + normHHMM(it.RemindTime)})
		}

		// 事件提醒
		for _, r := range doc.Reminders {
			if r.Done || strings.TrimSpace(r.Title) == "" {
				continue
			}
			bd := effectiveBeforeDays(r.RemindBeforeDays, eventDays)
			startMs, ok := reminderStartMs(r.Date, bd, r.Time, loc)
			if !ok || nowMs < startMs {
				continue
			}
			if ft := normHHMM(r.Time); ft != "" && ft != "00:00" {
				y, m, d, okd := parseDateYMD(today)
				if !okd {
					continue
				}
				hh, mm, _ := parseHHMM(ft)
				// 有具体时间：当天要等到该时刻再推（到点提醒，与前端 popupReadyOnDay 一致）
				if nowMs < time.Date(y, time.Month(m), d, hh, mm, 0, 0, loc).UnixMilli() {
					continue
				}
			} else if nowMin < morningMin {
				continue // 没填时间（默认 00:00）：当天 9:00 后再推，避免半夜打扰
			}
			// 去重键带日期/时间/提前天数指纹：同一天改了时间或提前天数后视为新条目，到点会再次推送（与前端 clear lastNotifiedDate 对齐）
			due = append(due, pushDue{Key: "event:" + r.ID + ":" + r.Date + ":" + normHHMM(r.Time) + ":" + fmt.Sprintf("%d", bd), Line: r.Title + " · " + pushStatusText(r.Date, today, r.Time)})
		}
	}

	// 周期账单（受「周期账单提醒」总开关控制；账单启用状态与是否提醒相互独立）
	if billRemind {
		for _, r := range doc.Recurring {
			if !r.Enabled || strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.NextDate) == "" {
				continue
			}
			bd := effectiveBeforeDays(r.RemindBeforeDays, billDays)
			startMs, ok := reminderStartMs(r.NextDate, bd, "", loc)
			if !ok || nowMs < startMs || nowMin < morningMin {
				continue
			}
			due = append(due, pushDue{Key: "bill:" + r.ID + ":" + r.NextDate + ":" + fmt.Sprintf("%d", bd), Line: r.Name + " · " + pushStatusText(r.NextDate, today, "")})
		}
	}

	return due, today
}

func buildPushPayload(due []pushDue, day string) []byte {
	// iOS 会在通知标题下自动追加一行「from <应用名>」（来自 manifest，无法移除），
	// 所以标题不再带「BoLog 提醒」，避免出现「BoLog 提醒 / from BoLog」重复。
	lines := make([]string, 0, 5)
	n := len(due)
	if n > 3 {
		n = 3
	}
	for _, d := range due[:n] {
		lines = append(lines, "· "+d.Line)
	}
	if len(due) > 3 {
		lines = append(lines, fmt.Sprintf("……还有 %d 项", len(due)-3))
	}
	b, _ := json.Marshal(pushNotification{
		Title: fmt.Sprintf("今天有 %d 项待办", len(due)),
		Body:  strings.Join(lines, "\n"),
		Tag:   "bolog-remind-" + day,
		URL:   "./",
	})
	return b
}

// ---------- 调度循环 ----------

/** 启动后台推送调度（main 中调用一次；测试可跳过） */
func (a *App) startPushLoop() {
	if a.cfg.PushDisabled {
		return
	}
	interval := a.cfg.PushTickSec
	if interval < 5 {
		interval = 20
	}
	log.Printf("[push] 推送调度已启动（每 %d 秒检查一次）", interval)
	go func() {
		time.Sleep(8 * time.Second)
		lastCleanup := int64(0)
		for {
			a.pushTick(time.Now(), &lastCleanup)
			time.Sleep(time.Duration(interval) * time.Second)
		}
	}()
}

func (a *App) pushTick(now time.Time, lastCleanup *int64) {
	rows, err := a.db.Query("SELECT DISTINCT user_id FROM push_subscriptions")
	if err != nil {
		return
	}
	var uids []string
	for rows.Next() {
		var uid string
		if rows.Scan(&uid) == nil {
			uids = append(uids, uid)
		}
	}
	_ = rows.Close()
	for _, uid := range uids {
		a.pushForUser(uid, now)
	}
	// 定期清理过期的去重记录（默认保留 14 天）
	if !a.cfg.PushDisabled && now.Unix()-*lastCleanup > 3600 {
		*lastCleanup = now.Unix()
		_, _ = a.db.Exec("DELETE FROM push_sent WHERE sent_at<?", now.AddDate(0, 0, -14).UnixMilli())
	}
}

func (a *App) pushForUser(uid string, now time.Time) {
	var dataJSON string
	err := a.db.QueryRow("SELECT data_json FROM sync_docs WHERE user_id=?", uid).Scan(&dataJSON)
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		return
	}
	var doc pushDoc
	if err := json.Unmarshal([]byte(dataJSON), &doc); err != nil {
		return
	}
	subs, err := a.userPushSubs(uid)
	if err != nil || len(subs) == 0 {
		return
	}
	vk, err := a.ensureVAPID()
	if err != nil {
		return
	}
	client := a.pushClient()
	subject := a.vapidSubject()
	for _, s := range subs {
		due, day := computePushDue(doc, s.TZOffset, s.BillDays, s.EventDays, s.BillRemind, s.ItemRemind, now)
		if len(due) == 0 {
			continue
		}
		// 该端点当天已推过的条目跳过
		sent := map[string]bool{}
		if rows2, e := a.db.Query("SELECT item_key FROM push_sent WHERE endpoint=? AND day=?", s.Endpoint, day); e == nil {
			for rows2.Next() {
				var k string
				if rows2.Scan(&k) == nil {
					sent[k] = true
				}
			}
			_ = rows2.Close()
		}
		pending := due[:0]
		for _, d := range due {
			if !sent[d.Key] {
				pending = append(pending, d)
			}
		}
		if len(pending) == 0 {
			continue
		}
		payload := buildPushPayload(pending, day)
		res := sendWebPush(client, pushSubscription{Endpoint: s.Endpoint, P256dh: s.P256dh, Auth: s.Auth}, payload, vk, subject, vapidPushTTL, now)
		if res.Err == "" {
			_, _ = a.db.Exec("UPDATE push_subscriptions SET last_ok_at=?, fail_count=0 WHERE endpoint=?", nowMs(), s.Endpoint)
			for _, d := range pending {
				_, _ = a.db.Exec("INSERT OR IGNORE INTO push_sent(endpoint,user_id,day,item_key,sent_at) VALUES(?,?,?,?,?)", s.Endpoint, uid, day, d.Key, nowMs())
			}
			log.Printf("[push] 已推送 %s（%d 项：%s）", pushEndpointShort(s.Endpoint), len(pending), day)
			continue
		}
		log.Printf("[push] 发送失败 %s: %s", pushEndpointShort(s.Endpoint), res.Err)
		if res.Gone {
			_, _ = a.db.Exec("DELETE FROM push_subscriptions WHERE endpoint=?", s.Endpoint)
		} else {
			_, _ = a.db.Exec("UPDATE push_subscriptions SET fail_count=fail_count+1 WHERE endpoint=?", s.Endpoint)
			_, _ = a.db.Exec("DELETE FROM push_subscriptions WHERE endpoint=? AND fail_count>=?", s.Endpoint, pushMaxFail)
		}
	}
}
