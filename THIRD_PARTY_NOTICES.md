# 第三方组件与开源许可声明

BoLog 本体代码采用 [MIT License](LICENSE)。构建与运行过程中使用了以下第三方开源组件，各自遵循其原始许可证：

## 1. LXGW WenKai（霞鹜文楷）字体
- 用途：客户端界面内嵌字体（`app/src/fonts/`）
- 项目地址：https://github.com/lxgw/LxgwWenKai
- 许可证：SIL Open Font License 1.1（完整文本见 `app/src/fonts/OFL.txt`）

## 2. go-webview2
- 用途：Go 语言的 WebView2 窗口与绑定封装（`app/shell/third_party/go-webview2`，含本项目本地修补以支持异步绑定与线程派发）
- 上游项目：https://github.com/jchv/go-webview2
- 许可证：MIT License（完整文本见 `app/shell/third_party/go-webview2/LICENSE`）
- WebView2 Loader SDK 相关许可：见 `app/shell/third_party/go-webview2/webviewloader/sdk/LICENSE.txt`

## 3. 其他 Go 依赖
完整依赖列表与校验见 `app/shell/go.mod`、`app/shell/go.sum` 以及 `server/go.mod`、`server/go.sum`，各依赖均遵循其上游开源许可证。
