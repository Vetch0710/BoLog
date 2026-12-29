<div align="center">
  <img src="app/src/logo.png" alt="BoLog 图标" width="88">
  <h1>BoLog</h1>
  <p><b>本地优先的每日日志 · 云同步版本分支</b></p>
  <p>把每天关心的小事记下来：打卡、记数、记账、重要日子。</p>
  <p>
    <a href="https://bobobo.cyou">官网</a> ·
    <a href="https://bobobo.cyou/bolog.html">产品详情</a> ·
    <a href="https://github.com/Vetch0710/BoLog/releases">下载</a>
  </p>
</div>

本分支（`dev-online`）为 BoLog 的**云同步版本分支**，包含邮箱账号、云同步与自动更新的客户端逻辑及 `server/` 服务端源码。纯离线稳定版本请使用 `main` 分支。

## 功能特性

- **每天一页**：打卡、记数、账本按分类记录；没记就是没记，不制造压力，也不催你。
- **回顾与趋势**：按事项查看多时间区间的打卡次数、数值变化与账本支出趋势。
- **记录明细**：按单日或时间段查看与清理记录，不影响事项本身。
- **重要日子**：自动计算生日、纪念日与今天相隔的天数。
- **一个账本**：分类可增可收起，统计口径保持一致。
- **云同步与自动更新**：邮箱注册登录，多设备自动同步；离线照常记录、联网自动补传；支持在线检查更新与静默升级。

## 从源码构建（云同步版本）

环境要求：Windows 10 / 11、Go 1.22+（可选 Node.js 跑 JS 测试、NSIS 3 打安装包）。

```bash
git clone -b dev-online https://github.com/Vetch0710/BoLog.git
cd BoLog/app/shell

# 本分支默认即为云同步构建
go test ./...
bash build.sh

# 若后续从 main 合并了 cloud 构建开关，请使用：
# TAGS=cloud bash build.sh
```

本地运行服务端：在 `server/` 目录执行 `go build -o bin/bolog-server.exe .` 后启动；配置项通过环境变量注入（`BOLOG_JWT_SECRET`、`BOLOG_DB_PATH`、`BOLOG_ADDR` 等），本地开发可设 `BOLOG_DEV=1` 免配邮件服务。客户端默认连接官方 API，测试时可通过环境变量 `BOLOG_API_BASE` 指向本地服务端地址。

## 许可

BoLog 基于 [MIT License](LICENSE) 开源，`© 2026 bobobo`。第三方组件许可见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
