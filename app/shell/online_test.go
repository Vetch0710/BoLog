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

	// 设备 A：注册 → 验证 → 本地写数据 → 同步上传
	dirA := filepath.Join(root, "devA")
	_ = os.MkdirAll(dirA, 0755)
	stA := newStorage(dirA)
	amA := newAccountManager(stA)
	smA := newSyncManager(stA, amA)

	reg := amA.Register("a@example.com", true, "")
	if reg["ok"] != true {
		t.Fatalf("register failed: %v", reg)
	}
	code, _ := reg["devCode"].(string)
	vc := amA.VerifyCode("a@example.com", code)
	if vc["ok"] != true {
		t.Fatalf("verify code failed: %v", vc)
	}
	ticket, _ := vc["ticket"].(string)
	comp := amA.CompleteRegister(ticket, "Password123")
	if comp["ok"] != true {
		t.Fatalf("complete register failed: %v", comp)
	}
	if !amA.loggedIn() {
		t.Fatal("should be logged in after complete")
	}

	base := createInitialState(nowMs())
	item := testItem(&base, "锻炼", float64(nowMs()))
	testLog(&base, item["id"].(string), "2026-12-20", float64(nowMs()))
	if err := writeLocalBody(stA, base); err != nil {
		t.Fatal(err)
	}
	res := smA.SyncNow()
	if res["ok"] != true || numInt64(res["revision"]) != 1 {
		t.Fatalf("device A first sync: %v", res)
	}
	if snap := amA.snapshot(); snap.Revision != 1 || snap.LastHash == "" || snap.LastSyncAt == 0 {
		t.Fatalf("A sync progress not saved: %+v", snap)
	}

	// 设备 B：登录 → 拉取云端
	dirB := filepath.Join(root, "devB")
	_ = os.MkdirAll(dirB, 0755)
	stB := newStorage(dirB)
	amB := newAccountManager(stB)
	smB := newSyncManager(stB, amB)
	lg := amB.Login("a@example.com", "Password123")
	if lg["ok"] != true {
		t.Fatalf("device B login failed: %v", lg)
	}
	res = smB.SyncNow()
	if res["ok"] != true || res["changed"] != true {
		t.Fatalf("device B pull failed: %v", res)
	}
	bodyB, hashB := readLocalBody(stB)
	if len(bodyB.Items) != 1 || bodyB.Items[0].(map[string]any)["name"] != "锻炼" || len(bodyB.Logs) != 1 {
		t.Fatalf("device B pulled data wrong: %v", bodyB.Items)
	}
	if numInt64(res["revision"]) != 1 || hashB == "" {
		t.Fatalf("device B revision = %v", res["revision"])
	}

	// 设备 B：改名并同步 -> revision 2
	bodyB, _ = readLocalBody(stB)
	bodyB.Items[0].(map[string]any)["name"] = "晨跑"
	bodyB.Items[0].(map[string]any)["updatedAt"] = float64(nowMs() + 1000)
	if err := writeLocalBody(stB, bodyB); err != nil {
		t.Fatal(err)
	}
	res = smB.SyncNow()
	if res["ok"] != true || numInt64(res["revision"]) != 2 {
		t.Fatalf("device B push failed: %v", res)
	}

	// 设备 A：本地仍在 rev1 基础上新增一个日子（未先拉取）→ 同步时服务端三方合并
	bodyA, _ := readLocalBody(stA)
	bodyA.Anniversaries = append(bodyA.Anniversaries, map[string]any{
		"id": uuidV4(), "name": "生日", "date": "2027-01-01", "createdAt": float64(nowMs()), "updatedAt": float64(nowMs()),
	})
	if err := writeLocalBody(stA, bodyA); err != nil {
		t.Fatal(err)
	}
	res = smA.SyncNow()
	if res["ok"] != true || res["merged"] != true || numInt64(res["revision"]) != 3 {
		t.Fatalf("device A merge sync failed: %v", res)
	}
	bodyA, _ = readLocalBody(stA)
	if bodyA.Items[0].(map[string]any)["name"] != "晨跑" || len(bodyA.Anniversaries) != 1 {
		t.Fatalf("merged result should keep B rename and A's new anniversary: %v / %v", bodyA.Items, bodyA.Anniversaries)
	}

	// 同一事项两边都改：B 先提交较旧版本，A 再提交较新版本 → 取较新（A）并返回冲突说明
	bodyB, _ = readLocalBody(stB)
	bodyB.Items[0].(map[string]any)["name"] = "跑步" // rev3 基础上改
	bodyB.Items[0].(map[string]any)["updatedAt"] = float64(nowMs() + 2000)
	_ = writeLocalBody(stB, bodyB)
	res = smB.SyncNow()
	if res["ok"] != true || numInt64(res["revision"]) != 4 {
		t.Fatalf("device B second edit failed: %v", res)
	}

	bodyA, _ = readLocalBody(stA) // A 还是 rev3 的「晨跑」+生日
	bodyA.Items[0].(map[string]any)["name"] = "晨练"
	bodyA.Items[0].(map[string]any)["updatedAt"] = float64(nowMs() + 5000)
	_ = writeLocalBody(stA, bodyA)
	res = smA.SyncNow()
	if res["ok"] != true || res["merged"] != true || numInt64(res["revision"]) != 5 {
		t.Fatalf("device A conflict merge failed: %v", res)
	}
	if c, ok := res["conflicts"].([]any); !ok || len(c) == 0 {
		t.Fatalf("expected conflict notice, got: %v", res["conflicts"])
	}
	bodyA, _ = readLocalBody(stA)
	if bodyA.Items[0].(map[string]any)["name"] != "晨练" || len(bodyA.Anniversaries) != 1 {
		t.Fatalf("conflict should keep newer A name and keep anniversary: %v", bodyA.Items)
	}

	// 退出登录：保留同步进度、清空令牌；同账号重登后直接同步不误报冲突
	amA.Logout()
	snap := amA.snapshot()
	if snap.RefreshToken != "" || snap.Revision != 5 || snap.SyncUser == "" {
		t.Fatalf("after logout should keep progress but clear token: %+v", snap)
	}
	if lg := amA.Login("a@example.com", "Password123"); lg["ok"] != true {
		t.Fatalf("relogin failed: %v", lg)
	}
	res = smA.SyncNow()
	if res["ok"] != true {
		t.Fatalf("sync after relogin failed: %v", res)
	}
	if res["code"] == "FIRST_SYNC_CONFLICT" {
		t.Fatal("same user relogin should not hit first-sync conflict")
	}

	// 退出登录后（同一账号）换台新电脑登录：能拉到最新
	dirC := filepath.Join(root, "devC")
	_ = os.MkdirAll(dirC, 0755)
	stC := newStorage(dirC)
	amC := newAccountManager(stC)
	smC := newSyncManager(stC, amC)
	if lg := amC.Login("a@example.com", "Password123"); lg["ok"] != true {
		t.Fatalf("device C login failed: %v", lg)
	}
	res = smC.SyncNow()
	if res["ok"] != true || res["changed"] != true {
		t.Fatalf("device C initial pull failed: %v", res)
	}
	bodyC, _ := readLocalBody(stC)
	if len(bodyC.Items) != 1 || bodyC.Items[0].(map[string]any)["name"] != "晨练" || len(bodyC.Anniversaries) != 1 {
		t.Fatalf("device C should see latest cloud data: %v", bodyC.Items)
	}

	// 注销账号：清空本地会话与同步进度，云端再登录失败
	del := amC.DeleteAccount("Password123")
	if del["ok"] != true {
		t.Fatalf("delete account failed: %v", del)
	}
	if lg := amA.Login("a@example.com", "Password123"); lg["ok"] == true {
		t.Fatal("login should fail after account deletion")
	}
}
