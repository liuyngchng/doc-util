#!/usr/bin/env bash
set -euo pipefail

# ────────────────────────────────────────────────────────────────
# 部署 docutil MCP 服务，参考 llm_agent 的部署方式：
#   - 复用虚拟网桥 llm_net，与其他 llm_agent 服务互通
#   - 以容器名 doc-util-mcp 注册到网桥，供网桥内其他容器访问
#
# 使用前先构建镜像：
#   ./build/build_mcp.sh
#
# 运行：
#   ./deploy/deploy_mcp.sh
#
# MCP 以 stdin/stdout JSON-RPC 方式运行，通常在客户端侧调用，
# 这里提供常驻容器模式，暴露 TCP 端口供外部 MCP client 连接。
# ────────────────────────────────────────────────────────────────

CONTAINER="doc-util-mcp"
SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="1.0.0"
IMAGE="doc-util-mcp:$VERSION"

# 确保镜像存在
if ! docker image inspect "$IMAGE" &>/dev/null; then
  echo "错误：镜像 $IMAGE 不存在，请先执行 ./build/build_mcp.sh"
  exit 1
fi

# 创建（或复用）虚拟网桥
docker network create llm_net 2>/dev/null || true

# 停止并删除旧容器（幂等）
docker stop "$CONTAINER" 2>/dev/null || true
docker rm "$CONTAINER" 2>/dev/null || true

echo "正在创建容器 $CONTAINER ..."
mkdir -p "$SCRIPT_DIR/logs"

# 二进制不打进镜像，必须由宿主机挂载提供。
BIN_PATH="$SCRIPT_DIR/bin/doc-util-mcp"
if [ ! -f "$BIN_PATH" ]; then
  echo "错误：未找到二进制 $BIN_PATH" >&2
  echo "请先执行 ./build/build_mcp.sh 生成 dist/bin/doc-util-mcp，并通过 delivery.sh 分发到服务器 bin/ 目录。" >&2
  exit 1
fi

docker run -dit --name "$CONTAINER" \
  --restart unless-stopped \
  --security-opt seccomp=unconfined \
  --network llm_net \
  -v "$BIN_PATH:/app/doc-util-mcp:ro" \
  -v "$SCRIPT_DIR/logs:/app/logs" \
  -e LOG_LEVEL=info \
  "$IMAGE"

echo "容器 $CONTAINER 已启动"
docker ps -a | grep "$CONTAINER" --color=always
echo "部署完成"
docker logs -f "$CONTAINER"