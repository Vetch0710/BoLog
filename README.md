<div align="center">
  <img src="app/src/logo.png" alt="BoLog 图标" width="88">
  <h1>BoLog</h1>
  <p><b>本地优先的每日日志</b></p>
  <p>把每天关心的小事记下来：打卡、记数、记账、重要日子。</p>
  <p>
    <a href="https://bobobo.cyou">官网</a> ·
    <a href="https://bobobo.cyou/bolog.html">产品详情</a> ·
    <a href="https://github.com/Vetch0710/BoLog/releases">下载</a>
  </p>
  <p>
    <img src="https://img.shields.io/badge/platform-Windows%2010%20%2F%2011-blue" alt="platform">
    <img src="https://img.shields.io/badge/license-MIT-green" alt="license">
  </p>
</div>

BoLog 是 **bobobo** 出品的 Windows 桌面每日日志软件。当前开源主线（`main`）为**纯离线本地版**：无需注册或登录，所有记录保存在本机 `data.json`；除「软件更新」检查新版本外不访问网络，不上传任何记录。云同步与多端互联将在后续版本开放，相关入口在界面中标注为「开发中」。

| 今天页 | 设置页 |
| --- | --- |
| ![BoLog 今天页](assets/screenshots/today.png) | ![BoLog 设置页](assets/screenshots/settings.png) |

## 功能特性

- **每天一页**：打卡点一下、记数填一个数、账单随手记一笔。没记就是没记，不制造压力，也不催你；打卡与记数支持备注。
- **账单与周期账单**：随手记与周期记分开——房租、会员等固定续费先定义（每月几号或每年几月几号），到期一键续费并自动顺延下次日期与提醒；账单分类可自由添加或收起，不影响历史记录与统计。
- **提醒与桌面气泡**：事件提醒与每日提醒精确到时分；到点弹出 BoLog 自绘的桌面气泡，汇总当天待办与提醒，点击查看详情，不抢当前窗口焦点。
- **回顾与趋势**：按事项查看近 7 天、30 天、本月或自定义区间的打卡次数、数值变化，以及账单的分类构成与支出趋势；「明细」页签按日期翻看与清理记录，删记录不会误删事项。
- **重要日子**：记下生日、纪念日、出发的日子，自动算出已经过了多少天，或还有多少天。
- **事项与回收站**：事项支持排序、同类型内名称唯一；删除的事项保留 30 天，可恢复或彻底删除。
- **本地数据与备份**：数据保存在安装目录的 `data` 文件夹，支持导出 JSON 备份、导入恢复、每日自动备份（可设置保留份数）与损坏自动恢复；升级或卸载都会保留数据；「重置数据」可一键恢复到初始状态。
- **软件更新**：启动自动检查新版本并在左下角提示，也可手动检查；更新说明逐条展示，下载、校验与安装均有进度提示，完成后自动重新打开。检查更新只访问更新服务器，不上传任何记录。

## 下载与安装

- **官网下载**：前往 [BoLog 产品页](https://bobobo.cyou/bolog.html) 下载当前正式版安装包。
- **GitHub 下载**：前往 [GitHub Releases](https://github.com/Vetch0710/BoLog/releases) 下载 `BoLog-Setup-1.4.0.exe` 或查看历史发布版本。

安装说明：
- 支持 Windows 10 / 11（x64），需要系统 Microsoft Edge WebView2 运行时（一般已自带）。
- 安装包暂未购买代码签名证书，首次运行 Windows 可能提示「未知发布者」，点「更多信息 → 仍要运行」即可；每个 Release 页面均附有安装包的 SHA-256 供核对。

## 从源码构建

桌面外壳使用 **Go + WebView2**（不使用 Electron），界面为原生 HTML / CSS / JavaScript，构建无需安装前端依赖。

环境要求：Windows 10 / 11、[Go 1.22+](https://go.dev/dl/)，可选 [Node.js](https://nodejs.org/)（仅运行单元测试）、NSIS 3（仅打安装包）。

```bash
git clone https://github.com/Vetch0710/BoLog.git
cd BoLog/app/shell

# 运行 Go 测试（rsrc.syso 已随仓库提供）
go test ./...

# 同步界面资源并编译纯离线版 bin/BoLog.exe
bash build.sh

# 编译同时生成 NSIS 安装包（输出至 app/release/）
MAKENSIS="/path/to/makensis" bash build.sh
```

其他命令：

```bash
# 前端纯 JS 单元测试（零第三方依赖）
cd app && npm test

# 云同步构建变体（启用账号、云同步与在线更新逻辑）
cd app/shell && TAGS=cloud bash build.sh
```

目录说明：

- `app/src/`：桌面端界面与内嵌字体
- `app/shell/`：Go + WebView2 桌面外壳、本地存储、备份、托盘与安装脚本
- `app/lib/` 与 `app/test/`：纯 JS 存储校验模块与单元测试
- `server/`：云端同步服务端 Go 源码（纯离线版本无需运行）

## 产品规划

- Windows 纯离线功能持续打磨与完善。
- 推出 Android / iOS 移动客户端，延续本地优先的数据体验。
- 开放云端同步与多端互联。

## 更新日志

各版本变更记录见 [CHANGELOG.md](CHANGELOG.md)，历史安装包见 [GitHub Releases](https://github.com/Vetch0710/BoLog/releases)。

## 许可

BoLog 基于 [MIT License](LICENSE) 开源，`© 2026 bobobo`。

内嵌字体为霞鹜文楷（SIL OFL 1.1），窗口绑定库为 go-webview2（MIT），详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
