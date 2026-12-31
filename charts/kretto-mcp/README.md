# kretto-mcp Helm chart

MCP server for [kretto](https://github.com/kretto-io/kretto): exposes kretto jobs, executions,
cronjobs and Actions to MCP clients (LLM agents) over the **Streamable HTTP** transport. The chart
renders a Deployment serving `/mcp` and `/healthz`, a Service, an optional Ingress, the metrics
endpoint with a ServiceMonitor and — optionally — HTTPS inside the pod.

## Install

```bash
# 1. the kretto service identity: the bearer-token-kretto-mcp key of the kretto credentials Secret
KRETTO_TOKEN="$(openssl rand -hex 24)"
kubectl -n kretto patch secret kretto-auth --type merge \
  -p "{\"stringData\":{\"bearer-token-kretto-mcp\":\"$KRETTO_TOKEN\"}}"

# 2. the kretto token of step 1 plus the gate token of the MCP endpoint itself
kubectl create namespace kretto-mcp
kubectl -n kretto-mcp create secret generic kretto-mcp-auth \
  --from-literal=kretto-token="$KRETTO_TOKEN" \
  --from-literal=http-auth-token="$(openssl rand -hex 24)"

helm install kretto-mcp ./charts/kretto-mcp --namespace kretto-mcp \
  --set kretto.url=http://kretto.kretto.svc:8080 \
  --set kretto.tokenSecretName=kretto-mcp-auth \
  --set http.auth.secretName=kretto-mcp-auth
```

The token in the `kretto-token` key must be the one kretto knows as `bearer-token-kretto-mcp`
(see the [main README](../../README.md)): kretto puts the name of the token into `auth_name`, so the
audit trail of every call says `kretto-mcp`.

What gets deployed: a Deployment, a Service (`ClusterIP`, port 8081), a ServiceAccount, optionally an
Ingress, a ServiceMonitor (with `metrics.enabled=true` and `metrics.serviceMonitor.enabled=true`),
and — when `envRenderConfigMap` / `envRenderSecret` are set — a ConfigMap and a Secret attached with
`envFrom`.

## Authentication modes

The server listens on a non-loopback address inside the pod, so it refuses to start without
authentication. Two modes, mutually exclusive (both use the single `Authorization` header):

| Mode | Values | What it does |
|---|---|---|
| static gate (default) | `kretto.tokenSecretName` + `http.auth.secretName` | kretto is called with one service token (`KRETTO_TOKEN`); the MCP endpoint itself is gated by a separate token (`HTTP_AUTH_TOKEN`) that is never sent to kretto |
| forward token | `http.forwardToken: true` (+ `http.toolProfiles`) | kretto is called with the bearer token of the MCP request; no `KRETTO_TOKEN`, no gate; the session is bound to the caller identity, the optional profiles give each kretto API client its own tool exposure |

`kretto.tokenSecretName` is optional in the static mode (a kretto without authentication needs no
token), `http.auth.secretName` is not: without a gate the pod restarts in a CrashLoop.

Contradictions fail the render: `http.forwardToken` together with `kretto.tokenSecretName` or
`http.auth.secretName`, `http.toolProfiles` without `http.forwardToken`, a `metrics.port` equal to
`service.port`. A missing gate is reported by the install notes (`NOTES.txt`) and refused by the
server itself.

### Per-client tool profiles

```bash
helm install kretto-mcp ./charts/kretto-mcp --namespace kretto-mcp \
  --set kretto.url=http://kretto.kretto.svc:8080 \
  --set http.forwardToken=true \
  --set "http.toolProfiles=mcp-ro=all;mcp-rw=all:write"
```

The client holding the kretto token `bearer-token-mcp-ro` sees the read-only exposure (6 tools); the
one holding `bearer-token-mcp-rw` sees all 11. The name is the `bearer-token-<name>` suffix of the
kretto Secret key, not a Kubernetes user.

## Key values

| Value | Default | Purpose |
|---|---|---|
| `image.registry` / `image.repository` / `image.tag` | `ghcr.io` / `kretto-io/kretto-mcp` / `v0.31.1` | image and immutable release tag |
| `service.port` | `8081` | MCP port inside the pod (`HTTP_ADDR=:<port>`); the Service and the Ingress use it |
| `kretto.url` | `http://kretto.kretto.svc:8080` | base URL of the kretto HTTP API (`KRETTO_URL`) |
| `kretto.tokenSecretName` / `.tokenSecretKey` | `""` / `kretto-token` | existing Secret with the kretto service token (static mode) |
| `http.auth.secretName` / `.secretKey` | `""` / `http-auth-token` | existing Secret with the MCP endpoint gate token |
| `http.forwardToken` | `false` | passthrough mode: the kretto call uses the token of the MCP request |
| `http.toolProfiles` | `""` | per-client exposure, `name=contours;…`; needs `http.forwardToken` |
| `tools` | `all` | tool exposure: contours, `:write`, `all` (`TOOLS`) |
| `http.stateless` | `false` | serve MCP without sessions: any replica count, any load balancer |
| `http.sessionTimeout` | `30m` | idle timeout of an MCP session (`HTTP_SESSION_TIMEOUT`) |
| `http.trustedProxies` | `""` | CIDRs of the proxies whose forwarded headers carry the client address |
| `http.tls.secretName` / `.mountPath` | `""` / `/etc/kretto-mcp/tls` | existing Secret (`tls.crt`, `tls.key`) for HTTPS inside the pod, hot-reloaded |
| `replicaCount` | `1` | with stateful sessions keep 1, or stick clients by `Mcp-Session-Id` |
| `metrics.enabled` / `.port` | `false` / `9091` | separate `/metrics` listener (`METRICS_ADDR`) |
| `metrics.serviceMonitor.enabled` | `false` | ServiceMonitor scraping the metrics port over protobuf |
| `resources.limits.memory` / `requests.memory` | `64Mi` / `16Mi` | the server idles at ~15 MB RSS |
| `goMemLimit.enabled` / `.ratio` | `true` / `0.9` | `GOMEMLIMIT` = ratio × `resources.limits.memory` |

Every other value is documented in [`values.yaml`](values.yaml) and validated by
[`values.schema.json`](values.schema.json). An explicit entry in `env` wins over the value the chart
derives for the same variable.

## Exposure notes

- **TLS.** Terminate it in the Ingress/Gateway (recommended) or pass an existing Secret via
  `http.tls.secretName`: `/mcp` and `/healthz` then serve HTTPS, the probes switch to `HTTPS` and the
  certificate is re-read every `tlsReloadInterval`. A plain HTTP endpoint on a non-loopback address
  logs a warning at start.
- **Behind an Ingress** set `http.trustedProxies` to the CIDR of the Ingress/gateway pods: otherwise
  the failure limiter (5 failed tokens per 5 minutes) keys every client to the Ingress pod address
  and one bad client blocks everybody.
- **Replicas.** An MCP HTTP session lives in the memory of one pod. `replicaCount: 1` is the working
  default; with more replicas either add affinity on the `Mcp-Session-Id` header (not a cookie: MCP
  clients keep no cookie jar) or set `http.stateless: true`.
- **Metrics** use native histograms only: quantiles need protobuf scraping (`scrapeProtocols` defaults
  to `ProtobufDelim`) and Prometheus ≥ 3. With `metrics.enabled: false` no `/metrics` is served at
  all — the server counts nothing.

## Development

```bash
make chart-check     # helm lint + render
make chart-unittest  # helm-unittest --strict (helm plugin install .../helm-unittest --version 1.3.0)
```
