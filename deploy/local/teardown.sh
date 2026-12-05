#!/usr/bin/env bash
# Remove everything the spike made on the test Mac, and nothing else: the three kiri-agent-spike* k3s containers,
# their data volumes, the relay, and ~/kiri-agent-spike. Run on the test Mac: bash ~/kiri-agent-spike/src/teardown.sh
set -uo pipefail
export PATH=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin
export DOCKER_HOST=${DOCKER_HOST:-unix://$HOME/.orbstack/run/docker.sock}
export DOCKER_CONFIG=$HOME/kiri-agent-spike/docker-config
for c in kiri-agent-spike-k3s kiri-agent-spike-argo kiri-agent-spike-flux; do
  if [ "$(docker inspect -f '{{index .Config.Labels "kiri-agent-spike"}}' "$c" 2>/dev/null)" = 1 ]; then
    docker rm -f "$c" && docker volume rm "$c-data"
  fi
done
[ -f "$HOME/kiri-agent-spike/relay.pid" ] && kill "$(cat "$HOME/kiri-agent-spike/relay.pid")" 2>/dev/null
docker image rm kiri-agent:0.0.3 kiri-agent-spike:0.0.1 kiri-agent-spike:0.0.2 kiri-agent-spike:0.0.3 mirror.gcr.io/rancher/k3s:v1.31.4-k3s1 2>/dev/null
rm -rf "$HOME/kiri-agent-spike"
