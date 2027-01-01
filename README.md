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

BoLog 是 **bobobo** 出品的 Windows 桌面每日日志软件。当前版本（2.0.0）支持**账号与自动云同步**：不登录时数据只保存在本机，照常离线记录；登录后每次修改自动同步到云端，同一账号可在多台设备使用。另有[手机网页版](https://bobobo.cyou/m/)（临时版，源码见 `web` 分支），与桌面端共用同一账号与云端数据。

| 今天页 | 设置页 |
| --- | --- |
| ![BoLog 今天页](assets/screenshots/today.png) | ![BoLog 设置页](assets/screenshots/settings.png) |

## 功能特性

- **每天一页**：打卡点一下、记数填一个数、账单随手记一笔。没记就是没记，不制造压力，也不催你；打卡与记数支持备注，打卡、保存记录与记账带短提示音（可在设置 → 声音中关闭或试听）。
- **账单与周期账单**：随手记与周期记分开——房租、会员等固定续费先定义（每月几号或每年几月几号），到期一键续费并自动顺延下次日期与提醒；账单分类可自由添加或收起，不影响历史记录与统计。
- **提醒与桌面气泡**：事件提醒与每日提醒精确到时分（新建事件默认当前时刻）；到点弹出 BoLog 自绘的桌面气泡并播放系统提示音，汇总当天待办与提醒，点击查看详情，不抢当前窗口焦点。「提醒」页与角标只统计事项提醒；周期账单的到期提醒属于账单自身的功能，在「设置 → 提醒」中通过「事项提醒」「周期账单提醒」两个总开关统一开启或关闭，周期账单的启用 / 停用仅控制账单本身。
- **回顾与趋势**：按事项查看近 7 天、30 天、本月或自定义区间的打卡次数、数值变化，以及账单的分类构成与支出趋势；「明细」页签按日期翻看与清理记录，删记录不会误删事项。
- **重要日子**：记下生日、纪念日、出发的日子，自动算出已经过了多少天，或还有多少天。
- **事项与回收站**：事项支持排序、同类型内名称唯一；删除的事项保留 30 天，可恢复或彻底删除。
- **账号与云同步**：用户名 + 密码 + 邮箱验证码注册，支持用户名或邮箱登录、忘记密码重置；登录后自动云同步（离线照常记录，联网自动补传），多设备按条目自动合并，服务端保留最近 30 个历史版本；个人信息页可换头像、改名、换邮箱、改密码、管理登录设备与注销账号。
- **本地数据与备份**：数据保存在安装目录的 `data` 文件夹，支持导出 JSON 备份、导入恢复、每日自动备份（可设置保留份数）与损坏自动恢复；升级或卸载都会保留数据；「重置数据」可一键恢复到初始状态。
- **软件更新**：启动自动检查新版本并在左下角提示，也可手动检查；更新说明逐条展示，下载、校验与安装均有进度提示，完成后自动重新打开。检查更新只访问更新服务器，不上传任何记录。

## 下载与安装

- **官网下载**：前往 [BoLog 产品页](https://bobobo.cyou/bolog.html) 下载当前正式版安装包。
- **GitHub 下载**：前往 [GitHub Releases](https://github.com/Vetch0710/BoLog/releases) 下载 `BoLog-Setup-2.0.0.exe` 或查看历史发布版本（v1.4.0 及更早为纯离线版本）。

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

# 同步界面资源并编译 bin/BoLog.exe
bash build.sh

# 编译同时生成 NSIS 安装包（输出至 app/release/）
MAKENSIS="/path/to/makensis" bash build.sh
```

其他命令：

```bash
# 前端纯 JS 单元测试（零第三方依赖）
cd app && npm test
```

目录说明：

- `app/src/`：桌面端界面与内嵌字体
- `app/shell/`：Go + WebView2 桌面外壳、本地存储、备份、托盘与安装脚本
- `app/lib/` 与 `app/test/`：纯 JS 存储校验模块与单元测试
- `server/`：云端同步服务端 Go 源码（账号、云同步与消息推送接口）

## 产品规划

- Windows 桌面端持续打磨与完善。
- 推出 Android / iOS 移动客户端（先本地离线，再接入云同步）。
- 完善多端同步与提醒推送体验。

## 更新日志

各版本变更记录见 [CHANGELOG.md](CHANGELOG.md)，历史安装包见 [GitHub Releases](https://github.com/Vetch0710/BoLog/releases)。

## 许可

BoLog 基于 [MIT License](LICENSE) 开源，`© 2026 bobobo`。

内嵌字体为霞鹜文楷（SIL OFL 1.1），窗口绑定库为 go-webview2（MIT），详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
