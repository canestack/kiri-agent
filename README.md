# Kiri agent

The Kiri agent runs inside a Kubernetes cluster and connects it to Kiri Deck
in Kiri Cloud. It only makes outbound HTTPS calls; nothing connects to it.

This is an early cut. It:

- joins once: trades a one-time join code (`kdj_…`) from Kiri Deck for an
  agent token (`kda_…`) and keeps the token in a Secret in its namespace;
- reports the cluster every 60 seconds through a read-only service account:
  Kubernetes version, nodes, pods, failing pods, namespaces (with CPU and
  memory from metrics-server when it is there), Helm releases and who keeps
  them in place (`managed_by`), the team's own Argo CD and Flux apps
  (`team_gitops`), and who the cluster's own RBAC lets in (`access`);
- reads desired state and commands and logs them. It does not act on them
  yet, and posts no command results.

The API it speaks is `docs/deck-agent-api.md` in kiri-cloud. Reports follow
it field for field, since the API refuses unknown fields. When an older API
refuses `team_gitops` or `managed_by`, the agent sends the older report and
tries the full one again every 15 minutes.

## Install

```sh
helm install kiri-agent oci://registry.runkiri.com/kiri/charts/kiri-agent \
  --namespace kiri-system --create-namespace \
  --set apiURL=https://edge.runkiri.com \
  --set joinCode=kdj_...
```

The join code is only needed for the first start. Once the token Secret
exists, the agent uses it and the code can be left out.

| Value | Default | What it is |
|---|---|---|
| `joinCode` | `""` | One-time join code from Kiri Deck. Stored in a Secret, read once. |
| `existingJoinSecret` | `""` | Pre-existing Secret name (key `code`) for static `kubectl apply` installs. |
| `apiURL` | `https://edge.runkiri.com` | Kiri Cloud API address. Must be `https://`. |
| `caPEM` | `""` | Extra CA certificate (PEM) to trust, for a private or dev Kiri Cloud (`--set-file caPEM=ca.pem`). System roots are always kept; certificate checks are never turned off. |
| `hostAliases` | `[]` | Pin a host name to an address, for setups without DNS. |
| `tokenSecret` | `kiri-agent-token` | Secret that holds the agent token. |
| `reportInterval` | `60s` | Time between reports (at least `10s`). |
| `image.repository`, `image.tag`, `image.pullPolicy` | `registry.runkiri.com/kiri/kiri-agent`, the chart's appVersion, `IfNotPresent` | Agent image. |

## What it may read

The chart's ClusterRole is read-only: nodes, pods, namespaces, services,
deployments, statefulsets, daemonsets, RoleBindings and ClusterRoleBindings,
metrics-server pod metrics, Argo CD Applications (and the `argocd-cm`
ConfigMap only), and Flux Kustomizations, HelmReleases and sources. Secrets
are `list` only, and the agent asks for metadata only (no values) to count
long-lived service account tokens and to read Helm release labels. In its own
namespace it may create, read and update its token Secret.

## Build

```sh
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/kiri-agent-linux-arm64 .
docker build -t kiri-agent:<version> .
```

`kiri-agent print-report` prints the report it would send, without sending
it, for checking against the contract (run it in the agent's pod with
`kubectl exec`).

`deploy/local/` holds the setup for local demo clusters (k3s in Docker with
Argo CD and Flux, sample RBAC) and is not part of the agent.
