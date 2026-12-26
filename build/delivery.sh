#!/usr/bin/env bash
# doc-util — 交付脚本：打包部署文件，可选导出 Docker 镜像
#
# 用法:
#   ./build/delivery.sh                     # 默认：仅打包部署文件（二进制 + 部署脚本）
#   ./build/delivery.sh image [version]     # 同时导出 Docker 镜像 + 部署文件
#
# 前置条件：
#   默认模式需已执行 ./build/build.sh（生成 dist/bin/doc-util）或
#   ./build/build_mcp.sh（生成 dist/bin/doc-util-mcp）；
#   image 模式需已构建出对应版本的镜像。
#
# 设计（参照 dp-agt）：
#   - Go 代码改动 → 只发 dist/bin/ 下的二进制（~17MB），宿主机挂载覆盖
#     镜像内置版本，重启容器即生效，不必重发 ~600MB 镜像。
#   - 模型 / onnxruntime / OpenCV / LibreOffice 等系统依赖改动 → 用
#     image 模式重发完整镜像。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
IMAGE_NAME="${IMAGE_NAME:-doc-util}"
VERSION_DEFAULT="1.0.0"

# ── Usage ────────────────────────────────────────────────────────
usage() {
  cat <<'EOF'
用法: ./build/delivery.sh [image] [version]

模式:
  (默认)  仅打包部署文件（bin/doc-util、bin/doc-util-mcp + 部署脚本），不导出镜像。
           日常改 Go 代码用这个：解压覆盖服务器上的二进制与脚本，重启容器即可。
  image   完整交付：docker save 导出镜像 + 打包部署文件。首次部署或
           升级模型 / onnxruntime / OpenCV / LibreOffice 等系统依赖时才需要。

参数:
  version  镜像版本号（位置参数）；默认取 VERSION 环境变量或内置默认值

示例:
  ./build/delivery.sh                 # 默认：仅打包部署文件
  ./build/delivery.sh image           # 导出镜像 + 部署文件
  ./build/delivery.sh image 1.0.1     # 显式版本
EOF
}

# ── 参数解析 ────────────────────────────────────────────────────
EXPORT_IMAGE=false
TAG_VERSION=""
for arg in "$@"; do
  case "$arg" in
    image)        EXPORT_IMAGE=true ;;
    -h|--help|help) usage; exit 0 ;;
    -*)
      echo "ERROR: 未知参数 '$arg'（用 -h 查看用法）" >&2
      exit 1
      ;;
    *)
      # 位置参数只接受版本号（如 1.0.0 / v1.0.0）。
      if ! [[ "$arg" =~ ^v?[0-9]+(\.[0-9]+){1,2}(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]]; then
        echo "ERROR: 无法识别的参数 '$arg'。位置参数仅接受版本号，或使用 image 导出镜像。" >&2
        exit 1
      fi
      TAG_VERSION="$arg"
      ;;
  esac
done

# Resolve version: $VERSION env > positional arg > built-in default.
TAG_VERSION="${TAG_VERSION:-${VERSION:-$VERSION_DEFAULT}}"
FULL_TAG="${IMAGE_NAME}:${TAG_VERSION}"

EXPORT_TS="$(date +%Y%m%d%H%M%S)"
TAR_OUT_DIR="$PROJECT_ROOT"

# ── 部署包：二进制 + 部署脚本。服务器解压覆盖后重启容器即生效。 ──
BUILD_DEPLOY_BASENAME="${IMAGE_NAME}-deploy-config.${TAG_VERSION}"
BUILD_DEPLOY_FILE="$TAR_OUT_DIR/${BUILD_DEPLOY_BASENAME}.${EXPORT_TS}.tar.gz"

build_deploy_config_pkg() {
  echo ""
  echo "=== 打包部署文件 ==="
  echo "[build-pkg] 清理历史部署包 (${IMAGE_NAME}-deploy-config.*.tar.gz)"
  find "$TAR_OUT_DIR" -maxdepth 1 -type f -name "${IMAGE_NAME}-deploy-config.*.tar.gz" -delete -print || true

  # 二进制在 dist/bin/，但服务器上应解压为 bin/（部署脚本挂载 $SCRIPT_DIR/bin/）。
  # 用 --transform 把 dist/bin/ 映射为 bin/。
  local bin_files=()
  [ -f "$PROJECT_ROOT/dist/bin/doc-util" ]     && bin_files+=(dist/bin/doc-util)
  [ -f "$PROJECT_ROOT/dist/bin/doc-util-mcp" ] && bin_files+=(dist/bin/doc-util-mcp)

  echo "[build-pkg] tar -czf -> ${BUILD_DEPLOY_FILE}"
  tar -czf "$BUILD_DEPLOY_FILE" \
    -C "$PROJECT_ROOT" \
    deploy/deploy.sh \
    deploy/deploy-host.sh \
    deploy/deploy_mcp.sh \
    ${bin_files[@]+"${bin_files[@]}"} \
    --transform='s,^dist/bin/,bin/,'
  ls -lh "$BUILD_DEPLOY_FILE"
}

# ────────────────────────────────────────────────────────────────
# 导出镜像（仅 image 模式）
# ────────────────────────────────────────────────────────────────
TAR_GZ_FILE=""
if [ "$EXPORT_IMAGE" = true ]; then
  # 校验镜像存在
  if ! docker image inspect "$FULL_TAG" >/dev/null 2>&1; then
    echo "ERROR: 镜像 $FULL_TAG 不存在，请先执行 ./build/build.sh $TAG_VERSION" >&2
    exit 1
  fi

  TAR_BASENAME="${IMAGE_NAME}.${TAG_VERSION}"
  TAR_FILE="$TAR_OUT_DIR/${TAR_BASENAME}.${EXPORT_TS}.tar"
  TAR_GZ_FILE="${TAR_FILE}.gz"

  echo ""
  echo "=== 导出 Docker 镜像 ==="
  echo "[export] 清理历史 docker image 导出文件 (${IMAGE_NAME}.${TAG_VERSION}.*.tar / .tar.gz)"
  find "$TAR_OUT_DIR" -maxdepth 1 -type f \
    \( -name "${IMAGE_NAME}.${TAG_VERSION}.*.tar.gz" -o -name "${IMAGE_NAME}.${TAG_VERSION}.*.tar" \) \
    -delete -print || true

  echo "[export] docker save ${FULL_TAG} -> ${TAR_FILE}"
  docker save "${FULL_TAG}" -o "$TAR_FILE"
  ls -lh "$TAR_FILE"

  echo "[export] 生成 tar.gz"
  gzip -f "$TAR_FILE"
  ls -lh "$TAR_GZ_FILE"
fi

# 默认模式下，若二进制不存在则提示先构建。
if [ "$EXPORT_IMAGE" = false ]; then
  if [ ! -f "$PROJECT_ROOT/dist/bin/doc-util" ] && [ ! -f "$PROJECT_ROOT/dist/bin/doc-util-mcp" ]; then
    echo "WARNING: dist/bin/ 下未找到二进制，请先执行 ./build/build.sh 或 ./build/build_mcp.sh" >&2
  fi
fi

# 无论哪种模式都打部署包（若二进制存在）
build_deploy_config_pkg

echo ""
echo "============================================"
if [ "$EXPORT_IMAGE" = true ]; then
  echo " 已导出镜像归档:   ${TAR_GZ_FILE}"
  echo " 已导出部署包:     ${BUILD_DEPLOY_FILE}"
else
  echo " 已导出部署包:     ${BUILD_DEPLOY_FILE}"
fi
echo ""
echo " 服务器上执行（在项目根目录解压覆盖）:"
echo "   tar -xzf $(basename "$BUILD_DEPLOY_FILE") -C /项目目录/"
echo " 覆盖后重启容器即生效（无需重发镜像）。"
if [ "$EXPORT_IMAGE" = true ]; then
  echo " 镜像升级：docker load -i $(basename "$TAR_GZ_FILE")"
fi
echo "============================================"
