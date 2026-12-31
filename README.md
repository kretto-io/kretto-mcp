<h1>
  <img src="icon.svg" width="40" height="40" alt="kretto-mcp"> kretto-mcp
</h1>

**An MCP server for [kretto](https://github.com/kretto-io/kretto): it gives an LLM agent the same view of jobs, executions, cronjobs and Actions the kretto HTTP API has — without handing the agent cluster credentials.**

[![License: Apache 2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

kretto-mcp is a [Model Context Protocol](https://modelcontextprotocol.io) server that speaks to the
kretto HTTP API with a bearer token. An MCP client (an IDE agent, a chat client) connects over stdio
or Streamable HTTP, sees a set of tools named by kretto domain (`kretto_list_jobs`,
`kretto_get_execution`, …) and calls them; kretto validates the task and runs the Job in Kubernetes.
The agent never talks to Kubernetes and never sees a kubeconfig.

The exposure is read-only by default: write tools are registered only when a tool contour is opened
with `:write`. Nothing that a proxy, a log or a session can leak is written by the server: tokens stay
in headers, logs go to stderr, and an MCP HTTP session is bound to the identity of the caller that
opened it.

## How it works

```
  MCP client (agent, IDE)                           kretto-mcp                       kretto
     stdio JSON-RPC  ───────────────►  tools (jobs, executions,      ── HTTP + Bearer ──►  HTTP API  ──►  Job / CronJob
     or POST /mcp    ◄───────────────   cronjobs, actions)             GET/POST /api/v1/*    (namespace)    (Kubernetes)
```

- **Two transports.** `stdio` by default (the MCP client starts the binary); `-http-addr` switches to
  MCP Streamable HTTP: `/mcp` for the protocol and `/healthz` for probes.
- **Request path.** A tool call becomes one or more kretto HTTP calls; the bearer token is attached by
  the client, the response is decoded into the typed model of the OpenAPI specification and returned
  to the agent as `structuredContent` plus a JSON text block.
- **Errors reach the agent structurally.** A non-2xx answer of kretto becomes an MCP tool error
  (`isError: true`); for 4xx the text carries the kretto `reason`/`message`, a 5xx answer is reported
  only as `kretto API: HTTP <status>` — the internal text of the server stays in the log.
- **Contract is generated.** The kretto API contract is vendored as
  `api/openapi/openapi.yaml`; the client in `internal/kretto/oapi` is generated from it
  (`make gen`), so a tool cannot drift from the specification unnoticed (`make gen-check` in CI).

## Tools

| Tool | Contour | Kind | What it does |
|---|---|---|---|
| `kretto_get_execution` | `executions` | read | execution result of a task by its id |
| `kretto_list_jobs` | `jobs` | read | list Jobs (filters: `action`, `state`, `id`, `trigger`, paging) |
| `kretto_get_job` | `jobs` | read | one Job by task id |
| `kretto_list_cronjobs` | `cronjobs` | read | list CronJobs (filters: `action`, `state`, paging) |
| `kretto_list_actions` | `actions` | read | list Actions — the summary view (never the full spec) |
| `kretto_get_action` | `actions` | read | one Action with its full spec |
| `kretto_create_job` | `jobs` | write | submit a task: the `id` is chosen by the caller; a retry with the same id is safe |
| `kretto_delete_job` | `jobs` | write | delete the Job of a task |
| `kretto_suspend_job` | `jobs` | write | suspend the Job of a task |
| `kretto_resume_job` | `jobs` | write | resume the Job of a task |
| `kretto_run_cronjob` | `cronjobs` | write | run a CronJob right now |

Every tool declares MCP annotations (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `title`), a
typed input schema and an object `outputSchema` — the output of `kretto_delete_job`,
`kretto_suspend_job` and `kretto_resume_job` is `{id, message}`.

### Tool exposure: `-tools` / `TOOLS`

The exposure is built from **contours** — `jobs`, `executions`, `cronjobs`, `actions`:

| Value | What is registered |
|---|---|
| `all` (default) | every contour, read-only: 6 tools |
| `jobs,cronjobs` | read tools of those contours only |
| `jobs:write` | read tools of `jobs` plus its write tools |
| `all:write` | all 11 tools |

The default is read-only on purpose: a write tool exists for the agent only when the deployment says
so explicitly. An unknown contour, an empty list or `:write` without a contour fails the start.

## Quick start

Requirements: a reachable kretto HTTP API and a bearer token of the MCP service identity.

**1. Create the token in kretto.** kretto reads its bearer tokens from the credentials Secret: the
key `bearer-token-<name>` gives the API client the name `<name>`. Use `kretto-mcp` as the name, so the
audit record of every call says `auth_name=kretto-mcp`:

```bash
kubectl -n kretto patch secret kretto-auth --type merge \
  -p "{\"stringData\":{\"bearer-token-kretto-mcp\":\"$(openssl rand -hex 24)\"}}"
```

**2. Run the server over stdio** — the MCP client starts the binary. Only `env` carries the token;
the `-kretto-token` flag does not exist on purpose, so a process listing never shows it:

```json
{
  "mcpServers": {
    "kretto": {
      "command": "/usr/local/bin/kretto-mcp",
      "args": ["-kretto-url", "http://kretto.kretto.svc:8080"],
      "env": {
        "KRETTO_TOKEN": "<the bearer-token-kretto-mcp value>",
        "TOOLS": "all"
      }
    }
  }
}
```

stdout is reserved for the JSON-RPC protocol: logs, warnings and the startup banner go to stderr.

**3. Or serve Streamable HTTP** — one endpoint for many clients:

```bash
export KRETTO_TOKEN=<the bearer-token-kretto-mcp value>
kretto-mcp \
  -kretto-url http://kretto.kretto.svc:8080 \
  -http-addr :8081 \
  -http-auth-token "$(openssl rand -hex 24)" \
  -tools all

curl -sS http://127.0.0.1:8081/healthz        # ok
```

The MCP endpoint is `POST /mcp`; the client presents `Authorization: Bearer <gate token>`. A
non-loopback `-http-addr` without a gate (`-http-auth-token`), without `-http-forward-token` or
without an enterprise authentication extension refuses to start.

**4. In Kubernetes** use the chart — it renders the Deployment, Service, optional Ingress, metrics
endpoint and ServiceMonitor, and takes all credentials from existing Secrets:

```bash
kubectl -n kretto-mcp create secret generic kretto-mcp-auth \
  --from-literal=kretto-token="$KRETTO_TOKEN" \
  --from-literal=http-auth-token="$(openssl rand -hex 24)"

helm install kretto-mcp ./charts/kretto-mcp --namespace kretto-mcp --create-namespace \
  --set kretto.url=http://kretto.kretto.svc:8080 \
  --set kretto.tokenSecretName=kretto-mcp-auth \
  --set http.auth.secretName=kretto-mcp-auth
```

See [`charts/kretto-mcp/README.md`](charts/kretto-mcp/README.md) for every value.

## Configuration

Priority: flag → environment → `.env` → default. `-use-env-file` reads a `.env` file from the
directory of the binary (plain `KEY=VALUE`, an already set variable wins — see
[`.env.example`](.env.example)).

| Flag | Environment | Default | Purpose |
|---|---|---|---|
| `-kretto-url` | `KRETTO_URL` | `http://localhost:8080` | base URL of the kretto HTTP API |
| — | `KRETTO_TOKEN` | `""` | bearer token of the MCP service identity (no flag on purpose) |
| `-tools` | `TOOLS` | `all` | tool exposure: contours, `:write`, `all` |
| `-log-level` | `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `-log-encoding` | `LOG_ENCODING` | `json` | `json` or `console`; always stderr |
| `-use-env-file` | — | `false` | read `.env` next to the binary |
| `-http-addr` | `HTTP_ADDR` | `""` | listen address of Streamable HTTP (`host:port`); empty keeps stdio |
| `-http-auth-token` | `HTTP_AUTH_TOKEN` | `""` | static gate token of the MCP endpoint; never forwarded to kretto |
| `-http-forward-token` | `HTTP_FORWARD_TOKEN` | `false` | call kretto with the bearer token of the MCP request |
| `-http-tool-profiles` | `HTTP_TOOL_PROFILES` | `""` | per-client exposure, `name=contours;…`; needs `-http-forward-token` |
| `-http-session-timeout` | `HTTP_SESSION_TIMEOUT` | `30m` | idle timeout of an MCP session (Go duration, positive) |
| `-http-stateless` | `HTTP_STATELESS` | `false` | serve MCP HTTP without sessions (any load balancer, any replica count) |
| `-http-trusted-proxies` | `HTTP_TRUSTED_PROXIES` | `""` | CIDRs of proxies whose `X-Forwarded-For`/`X-Real-IP` carry the client address |
| `-http-tls-cert` | `HTTP_TLS_CERT` | `""` | PEM certificate of the MCP HTTPS endpoint; needs `-http-tls-key` |
| `-http-tls-key` | `HTTP_TLS_KEY` | `""` | PEM private key of the MCP HTTPS endpoint certificate |
| `-tls-reload-interval` | `TLS_RELOAD_INTERVAL` | `1m` | period the TLS material files are checked for changes |
| `-otlp-protocol` | `OTEL_EXPORTER_OTLP_PROTOCOL` | `http` | `http` or `stdout` |
| `-otlp-endpoint` | `OTEL_EXPORTER_OTLP_ENDPOINT` | `""` | OTLP collector (`host:port` or URL); empty disables tracing |
| `-otlp-insecure` | `OTEL_EXPORTER_OTLP_INSECURE` | `false` | send spans over plain HTTP |
| `-otlp-sampler-type` | `OTEL_TRACES_SAMPLER` | `always_on` | `always_on`, `always_off`, `traceidratio`, `parentbased_traceidratio` |
| `-otlp-sampler-ratio` | `OTEL_TRACES_SAMPLER_ARG` | `0.5` | ratio of the ratio samplers (0..1) |
| `-otlp-certificate` | `OTEL_EXPORTER_OTLP_CERTIFICATE` | `""` | PEM CA certificates for the OTLP collector |
| `-otlp-client-certificate` | `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE` | `""` | PEM client certificate of the OTLP mTLS |
| `-otlp-client-key` | `OTEL_EXPORTER_OTLP_CLIENT_KEY` | `""` | PEM client key of the OTLP mTLS |
| `-metrics-addr` | `METRICS_ADDR` | `""` | separate `/metrics` listener (`host:port`); empty serves no metrics |

Conflicting settings fail the start instead of being guessed: `-http-auth-token` with
`-http-forward-token`, `-http-forward-token` with `KRETTO_TOKEN`, profiles without
`-http-forward-token`, TLS flags without `-http-addr`, a certificate without its key.

## Authentication and identity

Two modes, mutually exclusive (a single `Authorization` header cannot serve both):

**Static (default).** The server calls kretto with one configured token — the service identity
`KRETTO_TOKEN`, created on the kretto side as `bearer-token-kretto-mcp`. The MCP endpoint itself is
protected by the gate token `-http-auth-token`: the client presents it as `Authorization: Bearer`
and it is never forwarded to kretto. With `-http-addr` on a loopback address the gate may be omitted
(local development only).

**Forward (`-http-forward-token`).** Every kretto call carries the bearer token of the MCP HTTP
request: no `KRETTO_TOKEN`, no `-http-auth-token`. The token is checked through kretto
(`GET /api/v1/auth/status`), the MCP session is bound to the caller identity — a request with a
foreign `Mcp-Session-Id` answers `403 session user mismatch`, an invalid token `401`. A token that
kretto recognises without a name is identified by its SHA-256 fingerprint. This is the mode for
several consumers of one MCP endpoint: each brings its own kretto token.

### Per-client tool profiles (`-http-tool-profiles`)

With token forwarding the exposure can differ per kretto API client — the name is the
`bearer-token-<name>` suffix of the token the client presents:

```bash
-http-forward-token \
-http-tool-profiles "mcp-ro=all;mcp-rw=all:write"
```

A client without a profile gets the global `-tools` exposure. With `mcp-ro` in the example an agent
holding the token `bearer-token-mcp-ro` sees 6 read tools; an agent holding `bearer-token-mcp-rw`
sees all 11. The profiles are parsed at start: an unknown contour, an empty name or a duplicate fails
the start.

### Audit trail

- On the kretto side the trusted identity is the token name: the access log field `auth_name`, the
  span attribute `auth.name` and `GET /api/v1/auth/status` (`username`) say `kretto-mcp` (static
  mode) or the token of the caller (forward mode).
- In the kretto-mcp log every write tool call carries `client_name` and `client_version` from the MCP
  session and `user_agent` from the request header. `client_name` is **self-declared** by the MCP
  client: it is a convenience for the audit log, not an identity claim — the identity is `auth_name`
  on the kretto side. In stateless mode (`-http-stateless`) there is no session, so only `user_agent`
  remains.
- Tokens are never logged: the gate token is compared by SHA-256 digest, the resolver cache is keyed
  by token but logs only the resolved name.

### Failure limiter and trusted proxies

Repeated token failures from one address are throttled by a sliding-window limiter (5 failures in
5 minutes, the kretto defaults): further requests answer `429` with `Retry-After`, a successful
authentication resets the counter. The address is taken from `X-Forwarded-For`/`X-Real-IP` **only**
when the peer belongs to `-http-trusted-proxies` — behind an Ingress without that setting every
client would look like the Ingress pod and one bad client would block everybody. Set it to the CIDR
of the Ingress/gateway pods.

## Exposure over HTTP

The deployment side — TLS termination, trusted proxies and the replica/session options — is
covered in the [chart README](charts/kretto-mcp/README.md) (`Exposure notes`).

- **TLS.** Terminate it in the Ingress/Gateway (recommended) or set `-http-tls-cert`/`-http-tls-key`:
  `/mcp` and `/healthz` then serve HTTPS, the certificate pair is hot-reloaded every
  `-tls-reload-interval`, and `curl --cacert ca.crt https://host/healthz` answers `ok`. A non-loopback
  plain-HTTP endpoint logs a warning at start.
- **Replicas and sessions.** An MCP HTTP session lives in the memory of the pod. One replica is the
  working default; with two or more, either stick the clients to a pod by the `Mcp-Session-Id` header
  or set `-http-stateless` (no session id is issued, `GET`/`DELETE /mcp` answer `405`, any load
  balancer and any replica count works, the audit falls back to `user_agent`).
- **Idle sessions.** `-http-session-timeout` (default `30m`) closes an idle session: the next request
  with its `Mcp-Session-Id` answers `404 session not found` and the client re-initialises.
- **Health.** `GET /healthz` answers `200 ok` without authentication — that is what the probes use.

## Observability

**Traces (OpenTelemetry).** Disabled while `OTEL_EXPORTER_OTLP_ENDPOINT` is empty. When it is set,
spans are exported over OTLP/HTTP (`-otlp-protocol http`) or written to stderr
(`-otlp-protocol stdout`):

- span `POST /mcp` on the HTTP transport — the incoming `traceparent` is continued, `/healthz` is
  not traced;
- span `tool <name>` around every tool call (in stdio it is the root span);
- a client span per kretto HTTP call; `traceparent` travels with the request, so the kretto span is
  its child, and `kretto_create_job` puts it into the `trace_context` of the task, so the Job (or the
  code it runs) can continue the same trace;
- `trace_id`/`span_id` are added to the tool and HTTP refusal logs.

`service.name` is `kretto-mcp`, `service.version` is the release tag. The sampler defaults to
`always_on` (a deployment makes few calls and each one matters). OTLP TLS material —
`-otlp-certificate` for the collector CA, `-otlp-client-certificate`/`-otlp-client-key` for mTLS —
is reloaded every `-tls-reload-interval`; certificates with a plain-HTTP endpoint fail the start.

**Metrics (Prometheus).** `-metrics-addr` starts a separate `/metrics` listener; with an empty
address no metrics are served at all (and nothing is counted). The set is deliberately small:

| Metric | Type | Labels |
|---|---|---|
| `kretto_mcp_tool_calls_total` | counter | `tool`, `result` (`ok`/`error`) |
| `kretto_mcp_tool_duration_seconds` | native histogram | `tool` |
| `kretto_mcp_kretto_requests_total` | counter | `method`, `route`, `code` |
| `kretto_mcp_kretto_requests_duration_seconds` | native histogram | `route`, `method` |
| `kretto_mcp_build_info` | gauge | `version`, `commit` |

`route` is the route template of the specification (`/api/v1/jobs/{id}`), never a raw path, and every
label is a closed set. Histograms are native only: quantiles need protobuf scraping and Prometheus ≥ 3
— a text scrape exposes `_sum`/`_count` only.

## Kubernetes

The chart is in [`charts/kretto-mcp`](charts/kretto-mcp): Deployment, Service, optional Ingress,
metrics endpoint with ServiceMonitor, optional HTTPS inside the pod. Credentials come from existing
Secrets only — the chart receives the names:

- `kretto.tokenSecretName` — Secret with the kretto token (`kretto-token`), the static mode identity;
- `http.auth.secretName` — Secret with the MCP endpoint gate token (`http-auth-token`);
- `http.forwardToken` + `http.toolProfiles` — the passthrough mode instead of both of the above.

The chart refuses to render when the endpoint would have no authentication at all, and when the
modes are mixed (`forwardToken` with a configured token or with a gate). See the
[chart README](charts/kretto-mcp/README.md) for the values and the TLS, proxy and replica notes.

The image is `ghcr.io/kretto-io/kretto-mcp:<release tag>` (linux/amd64, linux/arm64, signed with
cosign keyless). The binary uses stdio unless `-http-addr` is given.

## Build and test

```bash
make help         # every target
make build        # binary with the version metadata (-ldflags from git or VERSION=...)
make test         # go test ./... -count=1 (V=1 for -v)
make vet          # go vet ./...
make fmt-check    # gofmt -l . must print nothing
make cov          # cross-package coverage, generated oapi client excluded
make gen          # regenerate internal/kretto/oapi from api/openapi/openapi.yaml
make gen-check    # the generated client matches the spec
make docker-build # container image with the version build args
make chart-check  # helm lint + render of charts/kretto-mcp
make chart-unittest # Helm unit tests (helm-unittest plugin)
```

CI (`.github/workflows/ci.yml`) runs gofmt, `go vet`, `go build`, `go test ./... -race -count=1` and
`make gen-check`; `charts.yml` lints, renders and unit-tests the chart. A release tag `v*` builds the
binaries with GoReleaser, pushes the multi-arch image, signs it and attaches an SBOM; a `chart-v*` tag
publishes the chart to `oci://ghcr.io/kretto-io/charts`.

## What kretto-mcp is not

- **Not another kretto.** It holds no state and runs no jobs: everything a tool does is one kretto HTTP
  call.
- **Not a Kubernetes client.** It never reads a kubeconfig and never calls the Kubernetes API; what the
  agent may do is bounded by the kretto token it holds and the tool exposure of the deployment.
- **Not an authorization system.** In OSS kretto a bearer token is a named consumer, not a person: the
  token name is the identity. Per-human identity and scopes belong to the enterprise edition: the OSS
  tree carries only the extension seam (the `enterprise` build tag) and no enterprise behaviour.
- **Not a prompt/sampling server.** Server-to-client requests are not used; the server only answers
  `tools/list` and `tools/call`.

## Project status

- `kretto-mcp` is **pre-1.0**: tool names, schemas and flags may change between minor releases.
- The OSS tree builds on its own; an enterprise build adds behaviour through the `enterprise` build
  tag and the extension seam — nothing enterprise-specific lives here.
- Several packages are ported from kretto (`internal/ttlmap`, `internal/ratelimit`, `internal/files`,
  `internal/hotvalue`, `internal/tlsconfig`, `internal/tlsconfig/hotreload`, `internal/testutil`) —
  Apache License 2.0, see [NOTICE](NOTICE).

## Contributing

Issues and pull requests are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## License

Apache License 2.0 — see [LICENSE](LICENSE). Copyright 2026 Konstantin S.

The name and the logo are covered by the [trademark policy](TRADEMARK).

