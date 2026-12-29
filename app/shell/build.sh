#!/usr/bin/env bash
# 构建 BoLog Windows 桌面外壳（Go + WebView2）
#   - 同步 ../src 的界面与字体到 web/（go:embed 打包进 exe）
#   - go vet / go test / go build 产出 bin/BoLog.exe
#   - 若设置 MAKENSIS（makensis 可执行文件路径），顺带编译 release/BoLog Setup <版本>.exe
# 环境变量：
#   GO       go 可执行文件（默认 PATH 里的 go）
#   MAKENSIS makensis 可执行文件路径（可选）
#   GOPROXY  Go 模块代理（依赖已在本地缓存时可设 off）
#   TAGS     额外 Go 构建标签：默认空 = 纯离线版；TAGS=cloud 构建联网测试版
set -euo pipefail
cd "$(dirname "$0")"

GO_BIN="${GO:-go}"
export GOFLAGS="${GOFLAGS:--mod=mod}"

TAGS="${TAGS:-}"
BUILD_TAGS=()
if [ -n "$TAGS" ]; then
  BUILD_TAGS=(-tags "$TAGS")
fi

echo "==> 同步界面资源到 web/"
rm -rf web
mkdir web
touch web/.gitkeep
cp -r ../src/index.html ../src/app.js ../src/styles.css ../src/stats.js ../src/logo.png ../src/fonts.css ../src/fonts web/

echo "==> go vet / go test / go build（TAGS=${TAGS:-<offline>}）"
"$GO_BIN" vet "${BUILD_TAGS[@]}" ./...
"$GO_BIN" test "${BUILD_TAGS[@]}" ./...
"$GO_BIN" build "${BUILD_TAGS[@]}" -trimpath -ldflags "-s -w -H=windowsgui" -o bin/BoLog.exe .

echo "==> 完成: $(du -h bin/BoLog.exe | cut -f1)  bin/BoLog.exe"

if [ -n "${MAKENSIS:-}" ]; then
  echo "==> 编译 NSIS 安装包"
  "$MAKENSIS" -INPUTCHARSET UTF8 installer.nsi
  ls -lh ../release/*.exe
fi
