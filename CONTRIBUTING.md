# Contributing to kretto-mcp

Contributions are welcome: bug reports, documentation fixes, chart changes and
code. This file describes how to build and test the project and what a pull
request is expected to contain.

## Before you start

- **Bug or a small fix** — open a pull request, or an issue first if the
  behaviour needs a decision.
- **New tool or a change in the exposure model** — open an issue first:
  kretto-mcp has a deliberately narrow scope (see "What kretto-mcp is not" in
  the README), and the tool names, annotations and schemas are a contract with
  MCP clients.
- **Security vulnerability** — do not open an issue; follow
  [SECURITY.md](SECURITY.md).

Issues and pull requests are in English. Keep discussions technical and
respectful.

## Development setup

Requirements: Go (the version in `go.mod`). Optional: Helm with the
`helm-unittest` plugin for the chart, Docker for image builds and a stdio smoke
run.

```bash
make help            # list all targets
make build           # build the binary with the version metadata
make test            # Go tests
make test V=1        # -v
make cov             # cross-package coverage (the generated OpenAPI client is excluded)
make gen-check       # the generated OpenAPI client matches the vendored spec
```

The server needs a reachable kretto HTTP API (`-kretto-url`, default
`http://localhost:8080`) and a bearer token (`KRETTO_TOKEN`): create the token
on the kretto side as `bearer-token-kretto-mcp` (see the README).

Useful targets:

| Target | What it does |
|---|---|
| `make test` | Go tests (`make test V=1` for `-v`, `GO_TEST_FLAGS` for extra flags) |
| `make vet` | `go vet ./...` |
| `make fmt-check` | `gofmt -l .` must print nothing |
| `make cov` | cross-package coverage report (generated `oapi` excluded) |
| `make gen` | regenerate `internal/kretto/oapi` from the vendored OpenAPI spec |
| `make gen-check` | check that the generated client matches the spec |
| `make docker-build` | build the container image with the version build-args |
| `make chart-check` | `helm lint` and render the chart |
| `make chart-unittest` | Helm unit tests (needs the `helm-unittest` plugin) |

Checks to run before a pull request:

```bash
gofmt -l .          # must print nothing
go vet ./...
go test ./... -count=1
make gen-check      # when api/openapi/openapi.yaml changed
make chart-check    # when charts/** changed
make chart-unittest # when charts/** changed
```

## Updating the OpenAPI client

kretto-mcp keeps a vendored copy of the kretto OpenAPI specification in
`api/openapi/openapi.yaml` and generates the client into
`internal/kretto/oapi/kretto.gen.go` with `oapi-codegen`. After the
specification changes: copy the new file, run `make gen`, and do not edit the
generated file by hand — `make gen-check` runs in CI.

## Tests

- a bug fix comes with a regression test that fails without the fix;
- a new tool is covered by a test for the success path and for an error path,
  not by code only;
- tests live next to the package they test; MCP behaviour is tested through an
  in-memory session and `httptest.Server`, without a cluster and without a real
  kretto;
- every `Test…` function carries an English doc comment that says what contract
  it protects.

## Pull requests

- one topic per pull request; keep the diff focused;
- a clear title — pull requests become the release notes — and a description
  of what changed and why;
- update the README, `docs/`, `api/openapi/openapi.yaml` or the chart when the
  change affects them;
- the checks above must pass; CI runs the same checks.

## Releases

A tag `v*` on a green `main` runs GoReleaser (archives, checksums, SBOM), builds and pushes the
multi-arch image `ghcr.io/kretto-io/kretto-mcp` and signs it with cosign (keyless); a tag `chart-v*`
publishes `charts/kretto-mcp` to `oci://ghcr.io/kretto-io/charts` and signs the chart.

## Sign-off (DCO)

There is no CLA. Every commit must be signed off:

```bash
git commit -s
```

`Signed-off-by` confirms that you wrote the change or have the right to submit
it. Contributions are accepted under the Apache License 2.0 — the license of
this repository ([LICENSE](LICENSE)); Apache-2.0 section 5 covers contributions
submitted under the same terms.
