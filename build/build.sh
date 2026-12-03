#!/usr/bin/env bash
set -euo pipefail

# ────────────────────────────────────────────────────────────────
# Build the production Docker image for the headless HTTP server.
#   ./build/build.sh
#
# Uses BuildKit multi-stage build: the server binary is compiled and
# packaged into a slim production image in one buildx invocation.
# BuildKit manages Go caches internally (no host gocache needed).
# ────────────────────────────────────────────────────────────────

SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="1.0.0"

# ── Usage ───────────────────────────────────────────────────────
usage() {
  cat <<'EOF'
用法: ./build/build.sh [参数...]

参数说明:
  -x | verbose            输出 go build 的详细编译日志（--progress=plain）
  --no-prune              构建成功后不清理悬空镜像（默认清理）
  -h | --help             显示本帮助并退出

代理参数（可选，不带 = 时继承环境变量）:
  http_proxy=<url>        设置 HTTP 代理
  https_proxy=<url>       设置 HTTPS 代理
  no_proxy=<url>          设置不走代理的地址列表

示例:
  ./build/build.sh http_proxy=http://127.0.0.1:7890 https_proxy=http://127.0.0.1:7890

说明:
  直接构建生产 Docker 镜像 doc-util:$VERSION（Server 始终集成 OCR）。
EOF
}

cd "$SCRIPT_DIR"

if [[ ! -f "go.mod" ]]; then
  echo "ERROR: run this script from the docutil directory"
  exit 1
fi

if ! command -v docker &>/dev/null; then
  echo "ERROR: docker not found"
  exit 1
fi

# ── 参数解析 ────────────────────────────────────────────────────
PROGRESS=""
HTTP_PROXY_VAL=""
HTTPS_PROXY_VAL=""
NO_PROXY_VAL=""
PRUNE=true

for arg in "$@"; do
  case "$arg" in
    http_proxy=*|HTTP_PROXY=*)   HTTP_PROXY_VAL="${arg#*=}" ;;
    https_proxy=*|HTTPS_PROXY=*) HTTPS_PROXY_VAL="${arg#*=}" ;;
    no_proxy=*|NO_PROXY=*)       NO_PROXY_VAL="${arg#*=}" ;;
    -x|verbose)                  PROGRESS="--progress=plain" ;;
    --no-prune)                  PRUNE=false ;;
    -h|--help|help)              usage; exit 0 ;;
    *)                           echo "WARNING: 未知参数 '$arg'，已忽略（用 -h 查看用法）" ;;
  esac
done

# 不带 = 时继承环境变量
HTTP_PROXY_VAL="${HTTP_PROXY_VAL:-${HTTP_PROXY:-${http_proxy:-}}}"
HTTPS_PROXY_VAL="${HTTPS_PROXY_VAL:-${HTTPS_PROXY:-${https_proxy:-}}}"
NO_PROXY_VAL="${NO_PROXY_VAL:-${NO_PROXY:-${no_proxy:-}}}"

add_scheme() { local v="$1"; [[ -z "$v" || "$v" == *"://"* ]] && { printf '%s' "$v"; return; }; printf 'http://%s' "$v"; }
HTTP_PROXY_VAL="$(add_scheme "$HTTP_PROXY_VAL")"
HTTPS_PROXY_VAL="$(add_scheme "$HTTPS_PROXY_VAL")"

if [[ -n "$HTTP_PROXY_VAL" || -n "$HTTPS_PROXY_VAL" ]]; then
  export HTTP_PROXY="$HTTP_PROXY_VAL" HTTPS_PROXY="$HTTPS_PROXY_VAL"
  export http_proxy="$HTTP_PROXY_VAL" https_proxy="$HTTPS_PROXY_VAL"
  export NO_PROXY="$NO_PROXY_VAL"     no_proxy="$NO_PROXY_VAL"
  echo "代理: http=$HTTP_PROXY_VAL https=$HTTPS_PROXY_VAL no_proxy=$NO_PROXY_VAL"
fi

# ── Docker build args ───────────────────────────────────────────
BUILD_ARGS=()
if [[ -n "$HTTP_PROXY_VAL" || -n "$HTTPS_PROXY_VAL" ]]; then
  BUILD_ARGS+=(--build-arg "HTTP_PROXY=$HTTP_PROXY_VAL" --build-arg "HTTPS_PROXY=$HTTPS_PROXY_VAL" --build-arg "NO_PROXY=$NO_PROXY_VAL")
fi

if [[ -t 1 ]]; then
  usage
fi

# ---- 清理根目录历史导出产物（docker build 前，避免大 tar 进入 build context） ----
# 只删项目根目录一层（-maxdepth 1）。子目录里的依赖包（dist/cache/deps/go*.tar.gz 等
# Dockerfile 需要）不受影响。
echo "[prebuild] 清理根目录历史导出产物 (*.tar / *.tar.gz)"
find "$SCRIPT_DIR" -maxdepth 1 -type f \
  \( -name '*.tar' -o -name '*.tar.gz' \) \
  -delete -print || true
echo ""

# ── Go SDK + ONNX Runtime (download if missing) ─────────────────
GO_VERSION="1.24.13"
export GO_VERSION
"$SCRIPT_DIR/build/ensure_go_sdk.sh"
"$SCRIPT_DIR/build/ensure_onnxruntime.sh" \
  ${HTTP_PROXY_VAL:+"http_proxy=$HTTP_PROXY_VAL"} \
  ${HTTPS_PROXY_VAL:+"https_proxy=$HTTPS_PROXY_VAL"} \
  ${NO_PROXY_VAL:+"no_proxy=$NO_PROXY_VAL"}

# ── Build image must exist ──────────────────────────────────────
BUILD_IMAGE="doc-util-build:latest"
if ! docker image inspect "$BUILD_IMAGE" &>/dev/null; then
  echo "Building image $BUILD_IMAGE ..."
  docker buildx build \
    --load \
    "${BUILD_ARGS[@]}" \
    --build-arg "GO_VERSION=$GO_VERSION" \
    -t "$BUILD_IMAGE" \
    -f build/Dockerfile \
    .
  echo "Done."
fi

# Generate self-signed TLS certificate (idempotent) and stage into dist/.
"$SCRIPT_DIR/build/gen_cert.sh"
mkdir -p "$SCRIPT_DIR/dist"
cp -a "$SCRIPT_DIR/certs/cert.pem" "$SCRIPT_DIR/certs/key.pem" "$SCRIPT_DIR/dist/"

# ── Build production image ──────────────────────────────────────
echo ""
echo "=== Building doc-util:$VERSION (multi-stage, BuildKit) ==="
docker buildx build \
  --load \
  "${BUILD_ARGS[@]}" \
  ${PROGRESS:+"$PROGRESS"} \
  -t "doc-util:$VERSION" \
  -f build/Dockerfile.server \
  .

# Clean up staged certs from dist/ (keep certs/ as durable assets).
rm -f "$SCRIPT_DIR/dist/cert.pem" "$SCRIPT_DIR/dist/key.pem"

# 构建成功后清理悬空镜像（可用 --no-prune 跳过）
if $PRUNE; then
  "$SCRIPT_DIR/build/prune_images.sh"
fi

# ---- Export image to tar + tar.gz ----
# 输出到项目根目录，命名：doc-util.<version>.<timestamp>.tar(.gz)
IMAGE_NAME="doc-util"
FULL_TAG="${IMAGE_NAME}:${VERSION}"
TAR_BASENAME="${IMAGE_NAME}.${VERSION}"
TAR_OUT_DIR="$SCRIPT_DIR"
EXPORT_TS="$(date +%Y%m%d%H%M%S)"
TAR_FILE="$TAR_OUT_DIR/${TAR_BASENAME}.${EXPORT_TS}.tar"
TAR_GZ_FILE="${TAR_FILE}.gz"

echo ""
echo "=== 导出 Docker 镜像 ==="
echo "[export] 清理历史 docker image 导出文件 (${IMAGE_NAME}.*.tar / .tar.gz)"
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
# 部署脚本版本号硬编码，不依赖 package.json。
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
echo "=== Done ==="
echo "  Docker image: doc-util:$VERSION"
echo ""
echo "Run with:"
echo "  docker run -d --rm --name doc-util -p 20002:20002 \\"
echo "    -v \$(pwd)/logs:/app/logs \\"
echo "    doc-util:$VERSION"
echo "  docker logs -f doc-util"
echo ""
echo "HTTPS enabled by default (self-signed cert for localhost)."
echo "  Health check: curl -k https://localhost:20002/health"
echo "  Logs on host:  cat logs/server.log"
echo ""
echo " 镜像归档: ${TAR_GZ_FILE}"
echo " 部署包:   ${BUILD_DEPLOY_FILE}"