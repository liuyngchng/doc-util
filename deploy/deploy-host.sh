#!/usr/bin/env bash
set -euo pipefail

# ────────────────────────────────────────────────────────────────
# 部署 docutil HTTP 服务（host 网络模式，容器直接监听宿主机端口）
#
# 与 deploy/deploy.sh（llm_net 网桥模式）的差异：
#   - 使用 --network host，容器与宿主机共享网络栈，端口无需 -p 映射；
#     容器内监听哪个端口，宿主机就直接监听哪个端口。
#   - 不创建、也不依赖 llm_net 网桥。
#   - 其他容器/进程直接通过 http(s)://<宿主机IP>:<PORT> 访问本服务。
#
# 端口说明：
#   网桥模式对外端口是宿主机 20002 映射到容器 20002；
#   host 模式下容器端口即宿主机端口，为保持对外仍是 20002，
#   默认把 PORT 设为 20002（可用 PORT 环境变量覆盖）。
#
# 说明：host 模式仅在 Linux 上生效，Docker Desktop (Windows/macOS) 不支持。
#
# 使用前先构建镜像：
#   ./build/build.sh
#
# 运行：
#   ./deploy/deploy-host.sh
# ────────────────────────────────────────────────────────────────

CONTAINER="doc-util"
SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="1.0.0"
IMAGE="doc-util:$VERSION"

# host 模式下容器监听端口即宿主机端口。保持与网桥模式对外端口 20002 一致。
PORT="${PORT:-20002}"

# 确保镜像存在
if ! docker image inspect "$IMAGE" &>/dev/null; then
  echo "错误：镜像 $IMAGE 不存在，请先执行 ./build/build.sh"
  exit 1
fi

# 停止并删除旧容器（幂等）
docker stop "$CONTAINER" 2>/dev/null || true
docker rm "$CONTAINER" 2>/dev/null || true

echo "正在创建容器 $CONTAINER (--network host) ..."
mkdir -p "$SCRIPT_DIR/cache"

# 二进制不打进镜像，必须由宿主机挂载提供。缺失直接报错，避免版本来源不清。
BIN_PATH="$SCRIPT_DIR/bin/doc-util"
if [ ! -f "$BIN_PATH" ]; then
  echo "错误：未找到二进制 $BIN_PATH" >&2
  echo "请先执行 ./build/build.sh 生成 dist/bin/doc-util，并通过 delivery.sh 分发到服务器 bin/ 目录。" >&2
  exit 1
fi

docker run -dit --name "$CONTAINER" \
  --restart unless-stopped \
  --security-opt seccomp=unconfined \
  --network host \
  -e PORT="$PORT" \
  -v "$BIN_PATH:/app/doc-util:ro" \
  -v "$SCRIPT_DIR/logs:/app/logs" \
  -v "$SCRIPT_DIR/cache:/app/cache" \
  "$IMAGE"

echo "容器 $CONTAINER 已启动"
docker ps -a | grep "$CONTAINER" --color=always
echo "部署完成"

# 显示访问地址。TLS 默认启用（自签名证书），证书 SAN 为 localhost，
# 客户端需 --insecure；host 模式下端口即宿主机端口。
echo -e "\n\033[1;31m══════════════════════════════════════════════════════════════\033[0m"
echo -e "\033[1;31m  host 网络模式访问地址（宿主机 IP 或 localhost）：          \033[0m"
echo -e "\033[1;31m      https://localhost:${PORT}                             \033[0m"
echo -e "\033[1;31m  注意：证书为自签名（SAN: localhost），客户端需 -k/--insecure\033[0m"
echo -e "\033[1;31m      curl -k https://localhost:${PORT}/health               \033[0m"
echo -e "\033[1;31m══════════════════════════════════════════════════════════════\033[0m\n"

docker logs -f "$CONTAINER"
