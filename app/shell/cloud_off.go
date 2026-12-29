//go:build !cloud

package main

// 纯离线构建（默认）：不启用账号登录、云同步与在线更新，全部数据保存在本机。
// 联网测试版请使用 go build -tags cloud 构建（见 cloud_on.go）。
const cloudEnabled = false
const appVersion = "1.3.0"
