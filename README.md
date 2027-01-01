# BoLog 移动网页版（临时版 PWA）

临时在手机上使用的 BoLog 网页版：Safari 打开后「添加到主屏幕」，即可像 App 一样全屏使用。

- **线上地址**：https://bobobo.cyou/m/
- **与 Windows 正式版的关系**：在本仓库的 `web` 分支独立维护，与 Windows 桌面版共用同一账号与云端数据（服务端代码位于 `main` 分支 `server/`）。
- **数据语义**：纯在线。登录后日志/账单/分类全部保存在云端，每次保存直写云端；本机只存登录会话、界面偏好（提醒提前天数与提醒总开关）和同步进度。与 Windows 端同账号云同步互通。

## iPhone 使用步骤

1. 用 Safari 打开 https://bobobo.cyou/m/
2. 点底部「分享」→「添加到主屏幕」→ 添加
3. 从主屏幕图标进入，用现有 BoLog 账号登录（与 Windows 端同一账号即同一份数据）
4. 以后每次改完点保存就往云端写；断网时会明确提示「保存失败」，联网后自动补传

注意：不开启系统通知时，网页版只能在打开时显示应用内提醒；开启「设置 → 系统通知」后，app 关闭时到点也会由服务器推送系统通知（Web Push）。

## 系统通知（Web Push）

- 服务端：`BoLog/server/webpush.go`（VAPID ES256 + RFC 8291 aes128gcm 加密，仅用 Go 标准库与 `x/crypto/hkdf`）、`push.go`（订阅接口、到期判定、去重与调度循环）。订阅表 `push_subscriptions`、去重表 `push_sent`、VAPID 密钥表 `app_kv`（首次启动自动生成，也可用 `BOLOG_VAPID_PUBLIC_KEY` / `BOLOG_VAPID_PRIVATE_KEY` 覆盖；`BOLOG_PUSH_DISABLED=1` 只关调度循环，`BOLOG_PUSH_TICK` 调度间隔秒，默认 20）。
- 判定规则与前端 `reminders.js` 的 `collectPopupDue` 对齐：每日打卡/数值到点且当天未记录；事件进入提前天数提醒期（有具体时间要等到当天该时刻，无时间当天 9:00 后）；周期账单进入提醒期且 9:00 后。以上受「设置 → 提醒」两个总开关控制：`itemRemind`（事项提醒：事件 + 每日）与 `billRemind`（周期账单提醒），关闭哪一类就不再弹层也不推送，订阅时随订阅体上送并保存在 `push_subscriptions`（`item_remind` / `bill_remind`，默认开启）。按订阅上送的 `tz_offset` 算用户本地时间，同设备同天同条目只推一次（去重键带时间/日期/提前天数指纹：`daily:<id>:<时间>`、`event:<id>:<日期>:<时间>:<提前天数>`、`bill:<id>:<下次日期>:<提前天数>`；当天改了提醒时间/提前天数后视为新条目，到点会重新推送，与前端改提醒时清 `lastNotifiedDate` 对齐）。
- **提醒页与角标只统计事项提醒**（事件 + 每日），周期账单不出现在「提醒」页、今天页「近期提醒」与底部角标中；周期账单的到期提醒是账单自身的功能，仅通过弹层 / 系统通知触达，由「设置 → 提醒 → 周期账单提醒」统一开关。周期账单的「启用 / 停用」只控制账单本身（是否计入折合每月、能否周期记），与是否提醒无关。
- 前端：`push.js` 负责开启/关闭/测试，`sw.js` 监听 `push` 与 `notificationclick`。iOS 需 16.4+ 且必须从主屏幕图标（standalone）进入才允许申请通知权限；Safari 普通标签页只能提示「需添加到主屏幕」。
- 提示音与横幅由系统通知设置决定（静音开关、专注模式、通知样式），网页无法自定义提示音。
- 通知文案：标题只用汇总行（`今天有 N 项待办` / 测试为 `通知测试`），正文是条目行，标题不带 `BoLog`。原因：iOS 会在标题下自动追加一行 `from <应用名>`（取 manifest / 主屏图标名），网页无法移除，所以标题再写「BoLog 提醒」会出现重复；现在整条通知只出现一次 BoLog（即 `from BoLog`）。
- **iOS 在 app 正打开（前台）时不显示通知横幅**：这是 Apple 对 Web Push 的限制，网页无法让前台也弹系统横幅（原生 App 才能做到）。所以提醒分两条路走，保证“不管用没用 app 都会被提醒”：
  - app 在前台 / 正在使用：`web-bridge.js` 的 `showReminderPopup` 在页面内弹出提醒弹层并播 `remind` 音效（与 Windows 端自绘气泡同一套判定：`reminders.js` 的 `collectPopupDue`，每秒检查，按天去重）；
  - app 在后台或关闭：服务端 Web Push 推送系统通知（提示音/横幅跟随系统设置）。
  - 「发送测试通知」会调 `POST /api/push/test {delay:5}`（服务端 0–30 秒延迟发送），点完立刻回桌面或锁屏，5 秒后收到才算验证通过。
- 事件提醒“到点”规则：事件进入提醒期后每天在当天设定时刻之后提醒一次（弹层 + 推送各按天一次）；有具体时间的事件当天到点前不提醒；时间为 `00:00`（视为未填时间）的事件按当天 9:00 后提醒/推送，避免半夜打扰。新建事件默认填当前时间（HH:mm），日期默认今天。
- 日期 / 时间选择：触屏设备（iPhone / iPad / Android）直接用系统原生日期、时间选择器（`app.js` 的 `isTouchNativePicker()`），不再叠加自绘面板，避免 iOS 原生选择器与自绘面板同时弹出；桌面端与 Windows 端继续用自绘的 `#datepicker` / `#timepicker`。
- 退出登录、撤销设备、注销账号时服务端会同步删除对应设备的推送订阅。

## 应用内音效

- `sfx.js` 用 Web Audio 实时合成短音（不加载音频文件），`window.BoSfx.play('check'|'uncheck'|'save'|'bill'|'remind')`。
- 触发点：打卡/取消打卡、保存数值记录、保存备注、保存账单、快速添加事项、保存事项编辑。
- 设置页「声音」可开关（`localStorage.bol_sfx`，默认开）并有「试听」按钮；iOS 静音键打开或静音模式时不响（系统限制）。
- iOS 首次出声前 `AudioContext` 是 `suspended` 且 `resume()` 异步：`play()` 要等 `resume()` resolve 后再播放，不能在 `state !== 'running'` 时直接返回（否则首次点击无声）。

## 目录与构建

- `src/`：源码（`app.js` 等来自桌面版前端，`web-bridge.js` 是网页版的 `window.bolog` 实现，`mobile.css` 是移动端布局，`sw.js` 只缓存应用外壳、不缓存接口）
- `build.mjs`：
  - `node build.mjs` → `dist/`（线上产物，CSP 仅允许 `connect-src 'self' https://api.bobobo.cyou`）
  - `node build.mjs --dev` → `dist-dev/`（本地联调用，CSP 额外放行 `http://127.0.0.1:* http://localhost:*`，配合 `BOLOG_DEV=1` 的 mock 服务端）

## 构建与发布

```bash
node build.mjs
```

生成的 `dist/` 为线上静态产物（包含 `index.html`、`manifest.webmanifest`、Service Worker 与全部脚本），整目录发布到网站 `/m/` 路径即可。发布前如需变更 Service Worker 缓存，改 `src/sw.js` 的 `CACHE` 版本号（`bolog-shell-vX`）。

## 适配约定（iOS 独立 Web App / PWA）

- **禁止缩放**：`viewport` 加 `maximum-scale=1.0, user-scalable=no`；`mobile.css` 给 `html` 设 `touch-action: pan-x pan-y` 与 `overflow-x: hidden`；`lockzoom.js` 拦截 iOS 的 `gesturestart/gesturechange/gestureend` 与多指 `touchmove`（iOS 10+ 会忽略 `user-scalable=no`）。放大后视觉视口 ≠ 布局视口会导致顶部栏被裁、卡片贴边等“错位”。
- **不使用 `viewport-fit=cover`**：独立模式下 `env(safe-area-inset-top)` 在部分 iOS 版本上为 0，若同时 cover 会让顶部栏被状态栏遮挡；不用 cover 时视口自动收在安全区内，CSS 里的 `env(safe-area-inset-*)` 退化为 0，按现有 52+12 / 62+22 的留白计算。
- **更新后首次打开**：SW 对静态资源是缓存优先（后台补新）且 `skipWaiting/clients.claim`，从主屏图标重开 app 一次或两次后新版本生效。

## 服务端依赖

- 接口服务 `https://api.bobobo.cyou` 的 CORS 白名单：`BOLOG_CORS_ORIGINS` 默认 `https://bobobo.cyou,https://www.bobobo.cyou`（`BOLOG_DEV=1` 时额外放行 localhost/127.0.0.1）
- 静态托管需为 `*.webmanifest` 返回 `Content-Type: application/manifest+json`
