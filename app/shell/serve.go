package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"io/fs"
	"net"
	"net/http"
	"path"
	"regexp"
	"strings"
)

// 前端界面（构建时由 build 脚本从 ../src 同步进来，界面代码与旧外壳完全一致）
//
//go:embed all:web
var webAssets embed.FS

func randomToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
}

// fonts/ 下只放文楷的分片字体与许可证
var fontAssetRe = regexp.MustCompile(`^fonts/(lxgwwenkai-(regular|bold)-subset-[0-9]+\.woff2|OFL\.txt)$`)

/**
 * 只监听 127.0.0.1 的临时静态服务，用一次性随机 token 作路径前缀。
 * WebView2 通过它加载界面（等价于旧版的 file:// 加载），进程退出即关闭。
 * 自己按文件返回内容（不用 http.FileServer，避免它对 /index.html 的 301 重定向行为）。
 */
func startAssetServer() (*http.Server, string, error) {
	sub, err := fs.Sub(webAssets, "web")
	if err != nil {
		return nil, "", err
	}
	prefix := "/" + randomToken() + "/"

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		debugLog("http %s %s", r.Method, r.URL.Path)
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, prefix)
		if name == "" {
			name = "index.html"
		}
		// 只允许 web/ 下的单层文件名，杜绝目录穿越
		if strings.ContainsAny(name, "\\") || strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		// 只允许根目录文件，或 fonts/ 下的字体分片（如 fonts/lxgwwenkai-regular-subset-12.woff2），杜绝目录穿越
		if strings.Contains(name, "/") && !fontAssetRe.MatchString(name) {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ct := contentTypes[strings.ToLower(path.Ext(name))]
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()

	url := "http://" + ln.Addr().String() + prefix + "index.html"
	return srv, url, nil
}
