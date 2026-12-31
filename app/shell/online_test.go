package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func waitHealth(url string) bool {
	for i := 0; i < 60; i++ {
		resp, err := http.Get(url + "/api/health")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return true
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

func testItem(b *stateBody, name string, updatedAt float64) map[string]any {
	it := map[string]any{
		"id": uuidV4(), "name": name, "type": "check", "unit": "", "active": true,
		"createdAt": float64(nowMs()), "updatedAt": updatedAt,
	}
	b.Items = append(b.Items, it)
	return it
}

func testLog(b *stateBody, itemID, date string, updatedAt float64) map[string]any {
	l := map[string]any{
		"id": uuidV4(), "itemId": itemID, "date": date, "value": 1.0, "note": "",
		"createdAt": float64(nowMs()), "updatedAt": updatedAt,
	}
	b.Logs = append(b.Logs, l)
	return l
}

type testDevice struct {
	root string
	st   *Storage
	am   *accountManager
	sm   *syncManager
	ssm  *sessionManager
}

func newTestDevice(t *testing.T, root string) *testDevice {
	t.Helper()
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	st := newStorage(root)
	am := newAccountManager(st)
	sm := newSyncManager(st, am)
	ssm := newSessionManager(root, st, am, sm)
	ssm.Boot()
	return &testDevice{root: root, st: st, am: am, sm: sm, ssm: ssm}
}

func itemNames(b stateBody) map[string]bool {
	out := map[string]bool{}
	for _, raw := range b.Items {
		if it, ok := asObject(raw); ok {
			if n, _ := it["name"].(string); n != "" {
				out[n] = true
			}
		}
	}
	return out
}

func registerOnDevice(t *testing.T, d *testDevice, username, email, password string) map[string]any {
	t.Helper()
	rc := d.am.RegisterCode(username, password, email)
	if rc["ok"] != true {
		t.Fatalf("register code %s: %v", username, rc)
	}
	code, _ := rc["devCode"].(string)
	return d.ssm.Register(username, password, email, code, true, "")
}

func TestAccountAndSyncIntegration(t *testing.T) {
	serverBin, err := filepath.Abs(filepath.Join("..", "..", "server", "bin", "bolog-server.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(serverBin); err != nil {
		t.Skip("server binary not built: " + serverBin)
	}
	root := t.TempDir()
	port := freePort(t)
	apiBase := fmt.Sprintf("http://127.0.0.1:%d", port)
	cmd := exec.Command(serverBin)
	cmd.Dir = filepath.Join("..", "..", "server")
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("BOLOG_ADDR=127.0.0.1:%d", port),
		"BOLOG_DB_PATH="+filepath.Join(root, "test.db"),
		"BOLOG_JWT_SECRET=integration-secret",
		"BOLOG_DEV=1",
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()
	if !waitHealth(apiBase) {
		t.Fatal("test server did not become healthy")
	}
	t.Setenv("BOLOG_API_BASE", apiBase)

	const pw = "Password123"

	// ---------- 设备 A：未登录本地数据 → 注册并上传 ----------
	devA := newTestDevice(t, filepath.Join(root, "devA"))
	anonA := createInitialState(nowMs())
	itemA := testItem(&anonA, "锻炼", float64(nowMs()))
	testLog(&anonA, itemA["id"].(string), "2026-12-20", float64(nowMs()))
	if err := writeLocalBody(devA.st, anonA); err != nil {
		t.Fatal(err)
	}
	regA := registerOnDevice(t, devA, "alice", "a@example.com", pw)
	if regA["ok"] != true || regA["mode"] != "uploadedLocal" {
		t.Fatalf("device A register+upload: %v", regA)
	}
	if !devA.am.active() {
		t.Fatal("device A should be logged in")
	}
	if meta := devA.am.snapshotMeta(); meta.Revision != 1 || meta.LastHash == "" {
		t.Fatalf("device A meta after upload: %+v", meta)
	}
	// 账号目录已切换，未登录本地数据原样保留
	if filepath.Base(devA.st.dataDir) != "profiles" && filepath.Dir(devA.st.dataDir) == devA.root {
		t.Fatalf("expected profile dir after login, got %s", devA.st.dataDir)
	}
	if names := itemNames(mustReadBody(t, devA.st)); !names["锻炼"] {
		t.Fatalf("account should contain uploaded local data: %v", names)
	}
	anonBefore, _ := readLocalBodyAt(t, devA.root)
	if !itemNames(anonBefore)["锻炼"] {
		t.Fatal("anonymous local data should be kept untouched")
	}
	if st := devA.sm.State(); st["status"] != "synced" || st["loggedIn"] != true {
		t.Fatalf("unexpected sync state on A: %v", st)
	}

	// ---------- 设备 B：新电脑登录同一账号 → 拉取云端 ----------
	devB := newTestDevice(t, filepath.Join(root, "devB"))
	lgB := devB.ssm.Login("alice", pw, "")
	if lgB["ok"] != true || lgB["mode"] != "usedCloud" {
		t.Fatalf("device B login: %v", lgB)
	}
	bodyB := mustReadBody(t, devB.st)
	if !itemNames(bodyB)["锻炼"] || len(bodyB.Logs) != 1 {
		t.Fatalf("device B pulled wrong data: %v", itemNames(bodyB))
	}

	// 设备 B 改名并同步 → rev 2
	bodyB.Items[0].(map[string]any)["name"] = "晨跑"
	bodyB.Items[0].(map[string]any)["updatedAt"] = float64(nowMs() + 1000)
	if err := writeLocalBody(devB.st, bodyB); err != nil {
		t.Fatal(err)
	}
	res := devB.sm.runSync()
	if res["ok"] != true || numInt64(res["revision"]) != 2 {
		t.Fatalf("device B push: %v", res)
	}

	// 设备 A：在 rev1 基础上新增一个日子（未先拉取）→ 同步时服务端三方合并
	bodyA := mustReadBody(t, devA.st)
	bodyA.Anniversaries = append(bodyA.Anniversaries, map[string]any{
		"id": uuidV4(), "name": "生日", "date": "2027-01-01", "createdAt": float64(nowMs()), "updatedAt": float64(nowMs()),
	})
	if err := writeLocalBody(devA.st, bodyA); err != nil {
		t.Fatal(err)
	}
	res = devA.sm.runSync()
	if res["ok"] != true || res["merged"] != true || numInt64(res["revision"]) != 3 {
		t.Fatalf("device A merge sync: %v", res)
	}
	bodyA = mustReadBody(t, devA.st)
	if bodyA.Items[0].(map[string]any)["name"] != "晨跑" || len(bodyA.Anniversaries) != 1 {
		t.Fatalf("merged result wrong: %v / %v", itemNames(bodyA), bodyA.Anniversaries)
	}

	// ---------- 离线降级 + 退出提示 + 重新登录续传 ----------
	offlineBase := "http://127.0.0.1:1"
	savedBase := devA.am.apiBase
	devA.am.apiBase = offlineBase
	bodyA = mustReadBody(t, devA.st)
	bodyA.Anniversaries = append(bodyA.Anniversaries, map[string]any{
		"id": uuidV4(), "name": "离线新增", "date": "2027-02-02", "createdAt": float64(nowMs()), "updatedAt": float64(nowMs()),
	})
	if err := writeLocalBody(devA.st, bodyA); err != nil {
		t.Fatal(err)
	}
	devA.sm.NotifyLocalChange()
	if st := devA.sm.State(); st["status"] != "pending" || st["dirty"] != true {
		t.Fatalf("expected pending after local change: %v", st)
	}
	// 离线退出（不强制）：先尝试同步失败 → 返回 PENDING_SYNC，仍保持登录与原数据
	lo := devA.ssm.Logout(false)
	if lo["ok"] != false || lo["code"] != "PENDING_SYNC" {
		t.Fatalf("offline logout without force should ask: %v", lo)
	}
	if !devA.am.active() {
		t.Fatal("should stay logged in when logout is pending")
	}
	if st := devA.sm.State(); st["status"] != "offline" || st["dirty"] != true {
		t.Fatalf("expected offline+pending state: %v", st)
	}
	// 强制退出：本地数据与待同步改动保留在账号目录，回到未登录本地空间
	profileDirA := devA.st.dataDir
	lo = devA.ssm.Logout(true)
	if lo["ok"] != true || lo["pending"] != true {
		t.Fatalf("force logout: %v", lo)
	}
	if devA.am.active() || devA.st.dataDir != devA.root {
		t.Fatalf("after logout should be in local space: active=%v dir=%s", devA.am.active(), devA.st.dataDir)
	}
	// 未登录空间仍是原来的匿名数据（没有「离线新增」）
	anonNow := mustReadBody(t, devA.st)
	if itemNames(anonNow)["生日"] {
		t.Fatal("anonymous space should not contain account data")
	}
	// 账号目录保留离线新增
	profBody, _ := readLocalBodyAt(t, profileDirA)
	foundOffline := false
	for _, raw := range profBody.Anniversaries {
		if a, ok := asObject(raw); ok && a["name"] == "离线新增" {
			foundOffline = true
		}
	}
	if !foundOffline {
		t.Fatal("pending offline change should stay in account profile dir")
	}
	// 恢复联网，重新登录同一账号 → 识别已有账号目录（不弹合并），自动补传离线改动
	devA.am.apiBase = savedBase
	re := devA.ssm.Login("alice", pw, "")
	if re["ok"] != true || re["mode"] != "resume" {
		t.Fatalf("relogin resume: %v", re)
	}
	profBody = mustReadBody(t, devA.st)
	if len(profBody.Anniversaries) != 2 {
		t.Fatalf("offline change should still be present: %v", profBody.Anniversaries)
	}
	// 强制同步一次并确认云端已包含离线新增
	if r := devA.sm.runSync(); r["ok"] != true {
		t.Fatalf("sync after relogin: %v", r)
	}
	if meta := devA.am.snapshotMeta(); meta.Revision < 4 {
		t.Fatalf("offline change should have been pushed, rev=%d", meta.Revision)
	}

	// ---------- 切换账号：数据空间互相隔离 ----------
	// A 退出 → 注册 bob（未登录空间有内容，会上传到 bob 账号）
	if lo := devA.ssm.Logout(false); lo["ok"] != true {
		t.Fatalf("logout A: %v", lo)
	}
	regBob := registerOnDevice(t, devA, "bob", "b@example.com", pw)
	if regBob["ok"] != true || regBob["mode"] != "uploadedLocal" {
		t.Fatalf("register bob on devA: %v", regBob)
	}
	bobNames := itemNames(mustReadBody(t, devA.st))
	if !bobNames["锻炼"] || bobNames["晨跑"] || bobNames["晨练"] {
		t.Fatalf("bob account should only contain anonymous-space data: %v", bobNames)
	}
	if bobProfile := devA.st.dataDir; bobProfile == profileDirA {
		t.Fatal("bob and alice must not share profile dir")
	}
	// 退回本地再登录 alice：看到的是 alice 的数据（晨跑、2 个日子），没有 bob 的影响
	if lo := devA.ssm.Logout(false); lo["ok"] != true {
		t.Fatalf("logout bob: %v", lo)
	}
	lgAgain := devA.ssm.Login("alice", pw, "")
	if lgAgain["ok"] != true || lgAgain["mode"] != "resume" {
		t.Fatalf("login alice again: %v", lgAgain)
	}
	aliceBody := mustReadBody(t, devA.st)
	if aliceBody.Items[0].(map[string]any)["name"] != "晨跑" || len(aliceBody.Anniversaries) != 2 {
		t.Fatalf("alice data contaminated after switching: %v", itemNames(aliceBody))
	}
	// 用邮箱登录同一账号也进入同一空间
	if lo := devA.ssm.Logout(false); lo["ok"] != true {
		t.Fatalf("logout alice: %v", lo)
	}
	lgEmail := devA.ssm.Login("a@example.com", pw, "")
	if lgEmail["ok"] != true || lgEmail["mode"] != "resume" {
		t.Fatalf("login alice by email: %v", lgEmail)
	}
	if filepath.Base(devA.st.dataDir) != filepath.Base(profileDirA) {
		t.Fatalf("email login should enter same profile dir: %s vs %s", devA.st.dataDir, profileDirA)
	}

	// ---------- 本机有数据 & 云端有数据：合并 / 用云端 / 用本机 ----------
	// 设备 D：未登录空间一条「D本机事项」 → 登录 alice：先要求选择，选合并
	devD := newTestDevice(t, filepath.Join(root, "devD"))
	anonD := createInitialState(nowMs())
	itemD := testItem(&anonD, "D本机事项", float64(nowMs()))
	_ = itemD
	if err := writeLocalBody(devD.st, anonD); err != nil {
		t.Fatal(err)
	}
	mr := devD.ssm.Login("alice", pw, "")
	if mr["ok"] != false || mr["code"] != "MERGE_REQUIRED" {
		t.Fatalf("expected MERGE_REQUIRED: %v", mr)
	}
	if devD.am.active() {
		t.Fatal("should not be logged in before merge decision")
	}
	if _, err := os.Stat(filepath.Join(devD.root, "session.json")); err == nil {
		t.Fatal("session file should not exist before merge decision")
	}
	revBefore := devA.am.snapshotMeta().Revision
	mg := devD.ssm.Login("alice", pw, "merge")
	if mg["ok"] != true || mg["mode"] != "merged" {
		t.Fatalf("merge login: %v", mg)
	}
	mergedBody := mustReadBody(t, devD.st)
	mNames := itemNames(mergedBody)
	if !mNames["D本机事项"] || !mNames["晨跑"] || len(mergedBody.Anniversaries) != 2 {
		t.Fatalf("merged login should combine both sides: %v anns=%d", mNames, len(mergedBody.Anniversaries))
	}
	if meta := devD.am.snapshotMeta(); meta.Revision <= revBefore {
		t.Fatalf("merged upload should bump revision: before=%d after=%d", revBefore, meta.Revision)
	}
	// 模拟应用重启：同一数据根重新创建会话 → 自动回到该账号空间
	devD2 := newTestDevice(t, devD.root)
	if !devD2.am.active() || devD2.st.dataDir != devD.st.dataDir {
		t.Fatalf("restart should restore active profile: active=%v dir=%s", devD2.am.active(), devD2.st.dataDir)
	}
	if r := devD2.sm.runSync(); r["ok"] != true {
		t.Fatalf("sync after restart: %v", r)
	}

	// 第二个账号 carol：用云端 / 用本机覆盖
	devC := newTestDevice(t, filepath.Join(root, "devC"))
	anonC := createInitialState(nowMs())
	testItem(&anonC, "Carol本机事项", float64(nowMs()))
	if err := writeLocalBody(devC.st, anonC); err != nil {
		t.Fatal(err)
	}
	if rc := registerOnDevice(t, devC, "carol", "c@example.com", pw); rc["ok"] != true {
		t.Fatalf("register carol: %v", rc)
	}
	_ = devC.ssm.Logout(false)

	// 设备 F：本机「F覆盖项」+ 选「用本机」→ 覆盖云端
	devF := newTestDevice(t, filepath.Join(root, "devF"))
	anonF := createInitialState(nowMs())
	testItem(&anonF, "F覆盖项", float64(nowMs()))
	if err := writeLocalBody(devF.st, anonF); err != nil {
		t.Fatal(err)
	}
	lf := devF.ssm.Login("carol", pw, "local")
	if lf["ok"] != true || lf["mode"] != "overwroteCloud" {
		t.Fatalf("overwrite cloud login: %v", lf)
	}
	if names := itemNames(mustReadBody(t, devF.st)); !names["F覆盖项"] || names["Carol本机事项"] {
		t.Fatalf("local overwrite should replace cloud data: %v", names)
	}

	// 设备 G：全新无数据 + 选「用云端」→ 拿到 F 覆盖后的云端
	devG := newTestDevice(t, filepath.Join(root, "devG"))
	anonG := createInitialState(nowMs())
	testItem(&anonG, "G将被忽略", float64(nowMs()))
	if err := writeLocalBody(devG.st, anonG); err != nil {
		t.Fatal(err)
	}
	lgG := devG.ssm.Login("carol", pw, "cloud")
	if lgG["ok"] != true || lgG["mode"] != "usedCloud" {
		t.Fatalf("use cloud login: %v", lgG)
	}
	if names := itemNames(mustReadBody(t, devG.st)); !names["F覆盖项"] || names["G将被忽略"] || names["Carol本机事项"] {
		t.Fatalf("use-cloud should mirror cloud, not local: %v", names)
	}

	// ---------- 注销账号：云端与本机账号目录都清除 ----------
	devBProfile := devB.st.dataDir
	del := devB.ssm.DeleteAccount(pw)
	if del["ok"] != true {
		t.Fatalf("delete account: %v", del)
	}
	if devB.am.active() || devB.st.dataDir != devB.root {
		t.Fatal("after delete account should return to local space")
	}
	if _, err := os.Stat(devBProfile); err == nil {
		t.Fatal("profile dir should be removed after account deletion")
	}
	if lg := devB.ssm.Login("alice", pw, ""); lg["ok"] == true {
		t.Fatalf("login after account deletion should fail: %v", lg)
	}
}

func mustReadBody(t *testing.T, st *Storage) stateBody {
	t.Helper()
	b, _ := readLocalBody(st)
	return b
}

func readLocalBodyAt(t *testing.T, dir string) (stateBody, string) {
	t.Helper()
	st := newStorage(dir)
	return readLocalBody(st)
}
