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
#
# 自定义网段（可选，默认由 Docker 自动分配 172.* 段）：
#   ./deploy/deploy.sh --subnet=11.234.0.0/16 --gateway=11.234.0.1
#   或环境变量：LLM_NET_SUBNET=11.234.0.0/16 LLM_NET_GATEWAY=11.234.0.1 ./deploy/deploy.sh
#
# 查看帮助：
#   ./deploy/deploy.sh --help
# ────────────────────────────────────────────────────────────────

CONTAINER="doc-util"
SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="1.0.0"
IMAGE="doc-util:$VERSION"

# 自定义 llm_net 子网（可选）。
#   默认不指定 IP 段，由 Docker 自动分配（172.*）。
#   可通过环境变量 LLM_NET_SUBNET / LLM_NET_GATEWAY，或命令行参数 --subnet= / --gateway= 覆盖。
#   例：./deploy/deploy.sh --subnet=11.234.0.0/16 --gateway=11.234.0.1
LLM_NET_SUBNET="${LLM_NET_SUBNET:-}"
LLM_NET_GATEWAY="${LLM_NET_GATEWAY:-}"

usage() {
  cat <<'EOF'
用法: ./deploy/deploy.sh [--subnet=<网段>] [--gateway=<网关>]

说明:
  部署 doc-util 容器到 llm_net 网桥。
  网段默认由 Docker 自动分配（172.*）；如需固定网段，用 --subnet 指定。

参数（均可选）:
  --subnet=<网段>      llm_net 网桥子网，如 11.234.0.0/16
  --gateway=<网关>     llm_net 网桥网关，配合 --subnet 使用
  -h | --help          显示本帮助并退出

也支持环境变量:
  LLM_NET_SUBNET=11.234.0.0/16 LLM_NET_GATEWAY=11.234.0.1 ./deploy/deploy.sh

示例:
  ./deploy/deploy.sh
  ./deploy/deploy.sh --subnet=11.234.0.0/16 --gateway=11.234.0.1
EOF
}

# 从命令行参数中抽取 --subnet / --gateway，其余参数忽略（本脚本原本不接受位置参数）。
PARSED_ARGS=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --subnet=*)  LLM_NET_SUBNET="${1#*=}" ;;
    --gateway=*) LLM_NET_GATEWAY="${1#*=}" ;;
    --subnet)    LLM_NET_SUBNET="${2:-}"; shift ;;
    --gateway)   LLM_NET_GATEWAY="${2:-}"; shift ;;
    -h|--help|help) usage; exit 0 ;;
    *)           PARSED_ARGS+=("$1") ;;
  esac
  shift
done
set -- "${PARSED_ARGS[@]}"

# 确保镜像存在
if ! docker image inspect "$IMAGE" &>/dev/null; then
  echo "错误：镜像 $IMAGE 不存在，请先执行 ./build/build.sh"
  exit 1
fi

# gateway 依赖 subnet；只传 gateway 不传 subnet 时 Docker 会报错，这里提前拦截。
if [[ -z "$LLM_NET_SUBNET" && -n "$LLM_NET_GATEWAY" ]]; then
  echo "错误：指定了 --gateway 但未指定 --subnet，请同时提供 --subnet=..."
  exit 1
fi

# 创建（或复用）虚拟网桥。已存在且显式指定 subnet 时校验网段；未指定时直接复用。
CREATE_ARGS=(--driver bridge)
if [[ -n "$LLM_NET_SUBNET" ]]; then
  CREATE_ARGS+=(--subnet="$LLM_NET_SUBNET")
  [[ -n "$LLM_NET_GATEWAY" ]] && CREATE_ARGS+=(--gateway="$LLM_NET_GATEWAY")
fi

if docker network inspect llm_net >/dev/null 2>&1; then
  if [[ -n "$LLM_NET_SUBNET" ]]; then
    current_subnet=$(docker network inspect llm_net --format '{{range .IPAM.Config}}{{.Subnet}}{{end}}' 2>/dev/null)
    if [ "$current_subnet" != "$LLM_NET_SUBNET" ]; then
      echo "错误：检测到 llm_net 网桥 subnet 为 $current_subnet，需要重建为 $LLM_NET_SUBNET"
      echo "请先 docker rm -f 相关容器，然后 docker network rm llm_net，再重新部署"
      exit 1
    fi
  fi
else
  if [[ -n "$LLM_NET_SUBNET" ]]; then
    echo "创建 llm_net 网桥 (driver=bridge, subnet=$LLM_NET_SUBNET)"
  else
    echo "创建 llm_net 网桥 (driver=bridge, 使用 Docker 默认网段)"
  fi
  docker network create "${CREATE_ARGS[@]}" llm_net
fi

# 停止并删除旧容器（幂等）
docker stop "$CONTAINER" 2>/dev/null || true
docker rm "$CONTAINER" 2>/dev/null || true

echo "正在创建容器 $CONTAINER ..."
mkdir -p "$SCRIPT_DIR/cache"

# 二进制不打进镜像，必须由宿主机挂载提供。
BIN_PATH="$SCRIPT_DIR/bin/doc-util"
if [ ! -f "$BIN_PATH" ]; then
  echo "错误：未找到二进制 $BIN_PATH" >&2
  echo "请先执行 ./build/build.sh 生成 dist/bin/doc-util，并通过 delivery.sh 分发到服务器 bin/ 目录。" >&2
  exit 1
fi

docker run -dit --name "$CONTAINER" \
  --restart unless-stopped \
  --security-opt seccomp=unconfined \
  --network llm_net \
  -v "$BIN_PATH:/app/doc-util:ro" \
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
