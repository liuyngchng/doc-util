#!/usr/bin/env bash
set -euo pipefail

# ────────────────────────────────────────────────────────────────
# 部署 docutil HTTP 服务，参考 llm_agent 的部署方式：
#   - 复用虚拟网桥 llm_net，与其他 llm_agent 服务互通
#   - 以容器名 doc-util 注册到网桥，供网桥内其他容器访问
#
# 使用前先构建镜像：
#   ./build/build.sh
#
# 运行：
#   ./deploy/deploy.sh
# ────────────────────────────────────────────────────────────────

CONTAINER="doc-util"
SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="1.0.0"
IMAGE="doc-util:$VERSION"

# 自定义 llm_net 子网（避开 Docker 默认 172.* 段；可用环境变量覆盖，如 LLM_NET_SUBNET=11.235.0.0/16）
LLM_NET_SUBNET="${LLM_NET_SUBNET:-11.234.0.0/16}"
LLM_NET_GATEWAY="${LLM_NET_GATEWAY:-11.234.0.1}"

# 确保镜像存在
if ! docker image inspect "$IMAGE" &>/dev/null; then
  echo "错误：镜像 $IMAGE 不存在，请先执行 ./build/build.sh"
  exit 1
fi

# 创建（或复用）虚拟网桥。已存在时校验 subnet，避免复用旧的默认 172.x 网桥。
if docker network inspect llm_net >/dev/null 2>&1; then
  current_subnet=$(docker network inspect llm_net --format '{{range .IPAM.Config}}{{.Subnet}}{{end}}' 2>/dev/null)
  if [ "$current_subnet" != "$LLM_NET_SUBNET" ]; then
    echo "错误：检测到 llm_net 网桥 subnet 为 $current_subnet，需要重建为 $LLM_NET_SUBNET"
    echo "请先 docker rm -f 相关容器，然后 docker network rm llm_net，再重新部署"
    exit 1
  fi
else
  docker network create \
    --driver bridge \
    --subnet="$LLM_NET_SUBNET" \
    --gateway="$LLM_NET_GATEWAY" \
    llm_net
fi

# 停止并删除旧容器（幂等）
docker stop "$CONTAINER" 2>/dev/null || true
docker rm "$CONTAINER" 2>/dev/null || true

echo "正在创建容器 $CONTAINER ..."
mkdir -p "$SCRIPT_DIR/cache"
docker run -dit --name "$CONTAINER" \
  --restart unless-stopped \
  --security-opt seccomp=unconfined \
  --network llm_net \
  -v "$SCRIPT_DIR/logs:/app/logs" \
  -v "$SCRIPT_DIR/cache:/app/cache" \
  -p 20002:20002 \
  "$IMAGE"

echo "容器 $CONTAINER 已启动"
docker ps -a | grep "$CONTAINER" --color=always
echo "部署完成"

# 显示 llm_net 网络内的访问地址（容器名 = DNS 主机名）
# 注意：TLS 默认启用（自签名证书），证书 SAN 为 localhost，其他容器需 --insecure
echo -e "\n\033[1;31m══════════════════════════════════════════════════════════════\033[0m"
echo -e "\033[1;31m  llm_net 网络内访问地址（同宿主机其他容器可用）：          \033[0m"
echo -e "\033[1;31m      https://doc-util:20002                          \033[0m"
echo -e "\033[1;31m  注意：证书为自签名（SAN: localhost），客户端需 -k/--insecure\033[0m"
echo -e "\033[1;31m      curl -k https://doc-util:20002/health           \033[0m"
echo -e "\033[1;31m══════════════════════════════════════════════════════════════\033[0m\n"

docker logs -f "$CONTAINER"
