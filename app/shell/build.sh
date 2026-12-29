#!/usr/bin/env bash
# 构建 BoLog 轻量外壳（Go + WebView2）
#   - 同步 ../src 的界面与字体到 web/（go:embed 打包进 exe）
#   - go vet / go test / go build 产出 bin/BoLog.exe
#   - 若设置 MAKENSIS（makensis 可执行文件路径），顺带编译 release/BoLog Setup 1.2.0.exe
# 环境变量：
#   GO       go 可执行文件（默认 PATH 里的 go）
#   MAKENSIS makensis 可执行文件路径（可选）
#   GOPROXY  Go 模块代理（依赖已在本地缓存时可设 off）
set -euo pipefail
cd "$(dirname "$0")"

GO_BIN="${GO:-go}"
export GOFLAGS="${GOFLAGS:--mod=mod}"

echo "==> 同步界面资源到 web/"
rm -rf web
mkdir web
cp -r ../src/index.html ../src/app.js ../src/styles.css ../src/stats.js ../src/logo.png ../src/fonts.css ../src/fonts web/

echo "==> go vet / go test / go build"
"$GO_BIN" vet ./...
"$GO_BIN" test ./...
"$GO_BIN" build -trimpath -ldflags "-s -w -H=windowsgui" -o bin/BoLog.exe .

echo "==> 完成: $(du -h bin/BoLog.exe | cut -f1)  bin/BoLog.exe"

if [ -n "${MAKENSIS:-}" ]; then
  echo "==> 编译 NSIS 安装包"
  "$MAKENSIS" -INPUTCHARSET UTF8 installer.nsi
  ls -lh ../release/*.exe
fi
