#!/usr/bin/env bash
# doc-util — 交付脚本：导出 Docker 镜像 + 打包部署文件
#
# 用法: ./build/delivery.sh
#
# 前置条件：已执行 ./build/build.sh 构建出对应版本的镜像。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="1.0.0"
IMAGE_NAME="doc-util"
FULL_TAG="${IMAGE_NAME}:${VERSION}"

# 校验镜像存在
if ! docker image inspect "$FULL_TAG" &>/dev/null; then
  echo "ERROR: 镜像 $FULL_TAG 不存在，请先执行 ./build/build.sh" >&2
  exit 1
fi

# ---- 导出镜像到 tar + tar.gz ----
TAR_BASENAME="${IMAGE_NAME}.${VERSION}"
TAR_OUT_DIR="$SCRIPT_DIR"
EXPORT_TS="$(date +%Y%m%d%H%M%S)"
TAR_FILE="$TAR_OUT_DIR/${TAR_BASENAME}.${EXPORT_TS}.tar"
TAR_GZ_FILE="${TAR_FILE}.gz"

echo ""
echo "=== 导出 Docker 镜像 ==="
echo "[export] 清理历史 docker image 导出文件 (${IMAGE_NAME}.${VERSION}.*.tar / .tar.gz)"
find "$TAR_OUT_DIR" -maxdepth 1 -type f \
  \( -name "${IMAGE_NAME}.${VERSION}.*.tar.gz" -o -name "${IMAGE_NAME}.${VERSION}.*.tar" \) \
  -delete -print || true

echo "[export] docker save ${FULL_TAG} -> ${TAR_FILE}"
docker save "${FULL_TAG}" -o "$TAR_FILE"
ls -lh "$TAR_FILE"

echo "[export] 生成 tar.gz"
gzip -f "$TAR_FILE"
ls -lh "$TAR_GZ_FILE"

# ---- 打包部署文件（server 部署必需，不含构建脚本/Dockerfile） ----
BUILD_DEPLOY_BASENAME="${IMAGE_NAME}-deploy-config.${VERSION}"
BUILD_DEPLOY_FILE="$TAR_OUT_DIR/${BUILD_DEPLOY_BASENAME}.${EXPORT_TS}.tar.gz"

echo ""
echo "=== 打包部署文件 ==="
echo "[build-pkg] 清理历史部署包 (${IMAGE_NAME}-deploy-config.*.tar.gz)"
find "$TAR_OUT_DIR" -maxdepth 1 -type f -name "${IMAGE_NAME}-deploy-config.*.tar.gz" -delete -print || true

echo "[build-pkg] tar -czf -> ${BUILD_DEPLOY_FILE}"
tar -czf "$BUILD_DEPLOY_FILE" \
  -C "$SCRIPT_DIR" \
  deploy/deploy.sh \
  deploy/deploy-host.sh \
  deploy/deploy_mcp.sh
ls -lh "$BUILD_DEPLOY_FILE"

echo ""
echo "============================================"
echo " 交付完成: ${FULL_TAG}"
echo " 镜像归档: ${TAR_GZ_FILE}"
echo " 部署包:   ${BUILD_DEPLOY_FILE}"
echo "============================================"
