#!/usr/bin/env bash
# 从 CI 发布的镜像部署；位置参数或 IMAGE 可指定 SHA 标签/摘要用于发布和回滚。
if [ -z "${BASH_VERSION:-}" ]; then
  exec bash "$0" "$@"
fi
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
CONTAINER_NAME=xauat_data_ai
SERVICE_NAME=xauat_data_ai
DEFAULT_IMAGE=ghcr.io/lijiajunply/xauat_data_ai:latest
if [[ "${USE_GHCR:-0}" != 1 && -n "${MIRROR_REGISTRY:-}" && -n "${MIRROR_NAMESPACE:-}" ]]; then
  DEFAULT_IMAGE="${MIRROR_REGISTRY}/${MIRROR_NAMESPACE}/xauat_data_ai:latest"
fi
export IMAGE="${IMAGE:-${1:-$DEFAULT_IMAGE}}"
export APP_PORT="${APP_PORT:-8080}"
export APP_BIND="${APP_BIND:-127.0.0.1}"
export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-xauat_data_ai}"
READY_TIMEOUT="${READY_TIMEOUT:-60}"

for cmd in docker curl; do
  command -v "$cmd" >/dev/null 2>&1 || { echo "错误：未找到 ${cmd}。" >&2; exit 1; }
done
docker compose version >/dev/null
if [[ ! "$APP_PORT" =~ ^[0-9]{1,5}$ ]] || (( 10#$APP_PORT < 1 || 10#$APP_PORT > 65535 )); then
  echo '错误：APP_PORT 必须是 1 到 65535 之间的端口号。' >&2
  exit 1
fi
if [[ ! "$READY_TIMEOUT" =~ ^[1-9][0-9]{0,3}$ ]]; then
  echo '错误：READY_TIMEOUT 必须是 1 到 9999 之间的秒数。' >&2
  exit 1
fi
[[ -f .env ]] || { echo '错误：缺少 deploy/.env，请复制 .env.example 并填写配置。' >&2; exit 1; }
compose=(docker compose -f docker-compose.production.yml)
if [[ "${COMPOSE_TLS:-0}" == 1 ]]; then
  compose+=(-f docker-compose.tls.yml)
fi
"${compose[@]}" config --quiet

previous_image=""
take_over=0
if docker container inspect "$CONTAINER_NAME" >/dev/null 2>&1; then
  owner="$(docker container inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$CONTAINER_NAME")"
  previous_image="$(docker container inspect -f '{{.Image}}' "$CONTAINER_NAME")"
  # 为旧镜像保留本地标签，即使 latest 被替换也可以回滚。
  rollback_image="xauat-data-ai:rollback-$(date -u +%Y%m%d%H%M%S)"
  if [[ -z "$owner" || "$owner" == '<no value>' ]]; then
    [[ "${TAKE_OVER:-0}" == 1 ]] || { echo '错误：同名容器不属于 Compose；确认后用 TAKE_OVER=1 接管。' >&2; exit 1; }
    take_over=1
  elif [[ "$owner" != "$COMPOSE_PROJECT_NAME" ]]; then
    echo "错误：同名容器属于 Compose project：${owner}，请设置 COMPOSE_PROJECT_NAME 沿用它。" >&2
    exit 1
  fi
  docker image tag "$previous_image" "$rollback_image"
fi

REGISTRY_HOST="${IMAGE%%/*}"
if [[ -n "${PULL_TOKEN:-}" ]]; then
  : "${PULL_USERNAME:?设置 PULL_TOKEN 时必须同时设置 PULL_USERNAME}"
  trap 'docker logout "$REGISTRY_HOST" >/dev/null 2>&1 || true' EXIT
  printf '%s' "$PULL_TOKEN" | docker login "$REGISTRY_HOST" --username "$PULL_USERNAME" --password-stdin
fi

echo "==> 拉取镜像 $IMAGE"
# 本地回滚标签已经存在，不尝试从仓库拉取。
if [[ "$IMAGE" != xauat-data-ai:rollback-* ]]; then
  "${compose[@]}" pull "$SERVICE_NAME"
fi
if (( take_over )); then
  docker rm -f "$CONTAINER_NAME" >/dev/null
fi
echo "==> 启动容器（project=${COMPOSE_PROJECT_NAME}）"
"${compose[@]}" up -d --no-build --pull never "$SERVICE_NAME"

# scratch 镜像没有 shell/curl，探针在宿主机运行；只读取 TLS 配置，不输出凭据。
tls_cert="$(docker container inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$CONTAINER_NAME" | sed -n 's/^TLS_CERT_FILE=//p')"
probe_host="$APP_BIND"
case "$probe_host" in
  0.0.0.0) probe_host=127.0.0.1 ;;
  '::'|'[::]') probe_host='[::1]' ;;
esac
scheme=http
probe=(curl --fail --silent --output /dev/null --noproxy '*' --connect-timeout 1 --max-time 2)
if [[ -n "$tls_cert" ]]; then
  scheme=https
  # 仅用于宿主机到自身容器的健康探测（证书通常签发给公网域名）。
  probe+=(--insecure)
fi
echo "==> 等待 /healthz 就绪（最多 ${READY_TIMEOUT}s）"
deadline=$((SECONDS + READY_TIMEOUT))
ready=0
while (( SECONDS < deadline )); do
  running="$(docker container inspect -f '{{.State.Running}}' "$CONTAINER_NAME")"
  [[ "$running" == true ]] || break
  if "${probe[@]}" "${scheme}://${probe_host}:${APP_PORT}/healthz"; then
    ready=1
    break
  fi
  sleep 1
done
if (( ! ready )); then
  echo '错误：服务未就绪，最近日志：' >&2
  docker logs --tail 60 "$CONTAINER_NAME" >&2 || true
else
  echo "==> 部署完成：${IMAGE}（${scheme}://${probe_host}:${APP_PORT}）"
fi
if [[ -n "$previous_image" ]]; then
  echo "回滚（沿用本次端口、TLS 等部署参数）：$0 $rollback_image"
fi
(( ready ))
