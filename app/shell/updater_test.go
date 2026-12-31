package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.0", "1.1.2", 1},
		{"1.2.0", "1.2.0", 0},
		{"1.2.0", "1.2.1", -1},
		{"v1.10.0", "1.9.9", 1},
		{"2.0", "1.99.99", 1},
		{"1.2.0-beta", "1.2.0", 0},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestIsHex64(t *testing.T) {
	if !isHex64("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef") {
		t.Fatal("valid hex64 rejected")
	}
	if isHex64("xyz") || isHex64("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdeg") {
		t.Fatal("invalid hex64 accepted")
	}
}

func TestUpdaterCheckUpdateAgainstLocalServer(t *testing.T) {
	sum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	body := `{"version":"1.5.0","url":"https://dl.example.com/win/BoLog-Setup-1.5.0.exe","sha256":"` + sum + `","size":123,"notes":"修复若干问题","publishedAt":"2026-12-31T00:00:00Z"}`
	hit := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit++
		if r.URL.Path != "/win/latest.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	up := &updater{st: newStorage(t.TempDir()), updateBase: srv.URL, client: srv.Client(), transport: nil}
	res := up.CheckUpdate()
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("检查更新应成功：%v", res)
	}
	if res["hasUpdate"] != true || res["latest"] != "1.5.0" || res["notes"] != "修复若干问题" || res["url"] == "" {
		t.Fatalf("应发现新版本 1.5.0：%v", res)
	}
	if hit != 1 {
		t.Fatalf("应请求一次 latest.json，实际 %d", hit)
	}

	// 清单版本低于当前版本：没有更新
	body = `{"version":"1.0.0","url":"https://dl.example.com/win/BoLog-Setup-1.0.0.exe","sha256":"` + sum + `"}`
	res = up.CheckUpdate()
	if ok, _ := res["ok"].(bool); !ok || res["hasUpdate"] != false {
		t.Fatalf("低版本不应提示更新：%v", res)
	}

	// 清单损坏：报错
	body = `{"version":"1.5.0","url":"","sha256":"bad"}`
	res = up.CheckUpdate()
	if ok, _ := res["ok"].(bool); ok {
		t.Fatalf("非法清单应报错：%v", res)
	}

	// 服务器不可达：返回错误而不是崩溃
	srv.Close()
	up2 := &updater{st: newStorage(t.TempDir()), updateBase: "http://127.0.0.1:1", client: &http.Client{Timeout: 500 * time.Millisecond}, transport: nil}
	res = up2.CheckUpdate()
	if ok, _ := res["ok"].(bool); ok {
		t.Fatalf("网络不通应返回失败：%v", res)
	}
}

func TestCleanUpdateEnvStripsHelperVars(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"BOLOG_APPLY_UPDATE=1",
		"BOLOG_UPDATE_PID=123",
		"BOLOG_UPDATE_SETUP=/x/setup.exe",
		"BOLOG_UPDATE_EXE=/app/BoLog.exe",
		"BOLOG_UPDATE_VERSION=1.5.0",
		"BOLOG_UPDATE_DATA=/app/data",
		"BOLOG_UPDATE_DRY=1",
		"BOLOG_DATA_DIR=/tmp/data",
	}
	out := cleanUpdateEnv(in, map[string]string{"BOLOG_UPDATE_NOTICE": "ok:1.5.0"})
	seen := map[string]string{}
	for _, kv := range out {
		k, v, _ := strings.Cut(kv, "=")
		seen[k] = v
	}
	for _, k := range []string{"BOLOG_APPLY_UPDATE", "BOLOG_UPDATE_PID", "BOLOG_UPDATE_SETUP", "BOLOG_UPDATE_EXE", "BOLOG_UPDATE_VERSION", "BOLOG_UPDATE_DATA", "BOLOG_UPDATE_DRY"} {
		if _, has := seen[k]; has {
			t.Fatalf("更新变量 %s 不应传给重启后的进程：%v", k, out)
		}
	}
	if seen["PATH"] != "/usr/bin" || seen["BOLOG_DATA_DIR"] != "/tmp/data" || seen["BOLOG_UPDATE_NOTICE"] != "ok:1.5.0" {
		t.Fatalf("普通环境变量 / 新增提示变量应保留：%v", out)
	}
}

func TestUpdateProgressPayload(t *testing.T) {
	p := updateProgressState{}
	p.reset()
	if got := p.payload(); got["phase"] != "checking" || got["percent"] != 0 || got["active"] != true {
		t.Fatalf("初始进度不对：%v", got)
	}
	p.set("downloading", 512, 1024, "正在下载")
	if got := p.payload(); got["percent"] != 50 || got["done"] != int64(512) || got["total"] != int64(1024) {
		t.Fatalf("下载一半应为 50%%：%v", got)
	}
	p.set("downloading", 4096, 1024, "超量也不超过 100")
	if got := p.payload(); got["percent"] != 100 {
		t.Fatalf("百分比应夹到 100：%v", got)
	}
	p.set("verifying", 2048, 2048, "校验")
	if got := p.payload(); got["percent"] != 100 || got["phase"] != "verifying" {
		t.Fatalf("校验阶段应为 100%%：%v", got)
	}
	p.fail("网络断开")
	if got := p.payload(); got["phase"] != "error" || got["error"] != "网络断开" || got["active"] != false {
		t.Fatalf("失败状态不对：%v", got)
	}
}
