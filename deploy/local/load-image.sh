#!/usr/bin/env bash
# Build the agent image (FROM scratch: nothing to pull) and load it into one k3s node's containerd.
# Usage: load-image.sh <k3s-container> [tag]
set -euo pipefail
export PATH=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
export DOCKER_HOST=${DOCKER_HOST:-unix://$HOME/.orbstack/run/docker.sock}
export DOCKER_CONFIG=$HOME/kiri-agent-spike/docker-config
NODE=$1 TAG=${2:-0.0.1}
cd "$HOME/kiri-agent-spike/src"
docker build -q -t "kiri-agent:$TAG" . >/dev/null
docker save "kiri-agent:$TAG" | docker exec -i "$NODE" ctr -n k8s.io images import - >/dev/null
docker exec "$NODE" crictl images | grep kiri-agent
