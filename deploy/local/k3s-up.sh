#!/usr/bin/env bash
# Start one k3s server in Docker (OrbStack engine on the test Mac), named kiri-agent-spike[-SUFFIX].
# Usage: k3s-up.sh <name> <host-port> <lan-ip>
# Images come through Harbor when it answers; otherwise through mirror.gcr.io (Docker Hub images) and quay.io /
# ghcr.io directly. k3s never falls back to Docker Hub (--disable-default-registry-endpoint).
set -euo pipefail
export PATH=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
NAME=$1 PORT=$2 LANIP=$3
# OrbStack's socket directly, with a clean client config (the user's config names a credential helper that
# isn't installed for non-interactive shells). Nothing in ~/.docker is changed.
export DOCKER_HOST=${DOCKER_HOST:-unix://$HOME/.orbstack/run/docker.sock}
export DOCKER_CONFIG=$HOME/kiri-agent-spike/docker-config
mkdir -p "$DOCKER_CONFIG"; [ -f "$DOCKER_CONFIG/config.json" ] || echo '{}' > "$DOCKER_CONFIG/config.json"
K3S_TAG=${K3S_TAG:-v1.31.4-k3s1}
DIR=$HOME/kiri-agent-spike/$NAME
mkdir -p "$DIR"
if [ "$(curl -sS -m 8 -o /dev/null -w '%{http_code}' https://harbor.canestack.com/v2/ || true)" = 401 ]; then
  IMG=harbor.canestack.com/dockerhub/rancher/k3s:$K3S_TAG
  cat > "$DIR/registries.yaml" <<'YAML'
mirrors:
  docker.io: {endpoint: ["https://harbor.canestack.com"], rewrite: {"^(.*)$": "dockerhub/$1"}}
  quay.io: {endpoint: ["https://harbor.canestack.com"], rewrite: {"^(.*)$": "quay/$1"}}
  ghcr.io: {endpoint: ["https://harbor.canestack.com"], rewrite: {"^(.*)$": "ghcr/$1"}}
  public.ecr.aws: {endpoint: ["https://harbor.canestack.com"], rewrite: {"^(.*)$": "ecr/$1"}}
YAML
  echo "registry: Harbor"
else
  IMG=mirror.gcr.io/rancher/k3s:$K3S_TAG
  cat > "$DIR/registries.yaml" <<YAML
mirrors:
  docker.io: {endpoint: ["https://mirror.gcr.io"]}
  quay.io: {endpoint: ["https://quay.io"]}
  ghcr.io: {endpoint: ["https://ghcr.io"]}
  public.ecr.aws: {endpoint: ["https://public.ecr.aws"]}
YAML
  echo "registry: Harbor not answering; mirror.gcr.io for Docker Hub images, quay.io and ghcr.io direct"
fi
if ! docker inspect "$NAME" >/dev/null 2>&1; then
  docker run -d --name "$NAME" --hostname "$NAME" --privileged \
    --label kiri-agent-spike=1 --restart unless-stopped \
    --tmpfs /run --tmpfs /var/run \
    -p "$PORT:6443" \
    -v "$DIR/registries.yaml:/etc/rancher/k3s/registries.yaml:ro" \
    -v "$NAME-data:/var/lib/rancher/k3s" \
    "$IMG" server --disable=traefik --disable=servicelb \
      --tls-san="$LANIP" --tls-san=127.0.0.1 --disable-default-registry-endpoint \
      --node-name "$NAME"
fi
for i in $(seq 1 90); do
  docker exec "$NAME" test -f /etc/rancher/k3s/k3s.yaml 2>/dev/null && break; sleep 2
done
docker exec "$NAME" cat /etc/rancher/k3s/k3s.yaml | sed "s#https://127.0.0.1:6443#https://127.0.0.1:$PORT#; s#: default\$#: $NAME#" > "$DIR/kubeconfig"
chmod 600 "$DIR/kubeconfig"
for i in $(seq 1 90); do
  kubectl --kubeconfig "$DIR/kubeconfig" get nodes 2>/dev/null | grep -q " Ready" && break; sleep 2
done
kubectl --kubeconfig "$DIR/kubeconfig" get nodes -o wide
