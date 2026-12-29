module bolog

go 1.22

require (
	github.com/jchv/go-webview2 v0.0.0-20260205173254-56598839c808
	golang.org/x/sys v0.0.0-20210218145245-beda7e5e158e
)

require (
	github.com/jchv/go-winloader v0.0.0-20250406163304-c1995be93bd1 // indirect
)

// 本地修补版 go-webview2：Dispatch 改用窗口消息（见 third_party/go-webview2/webview.go [BoLog 修补]）
replace github.com/jchv/go-webview2 => ./third_party/go-webview2
