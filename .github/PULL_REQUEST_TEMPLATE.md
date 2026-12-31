## What this PR does and why

<!-- What changed and why. Link the issue; use "Fixes #123" so it closes on merge. -->

## Special notes for the reviewer

<!-- Anything non-obvious: trade-offs, follow-ups, expected no-op behaviour. -->

## Checklist

- [ ] Tests cover the change (a regression test for a bug fix)
- [ ] Commits are signed off (`git commit -s`) — see `CONTRIBUTING.md`
- [ ] `make gen` was run (when `api/openapi/openapi.yaml` changed)
- [ ] `make chart-check` and `make chart-unittest` pass (when `charts/**` changed)

CI covers the rest: `gofmt`, `go vet ./...`, `go build ./...`, `go test ./... -race -count=1`,
`make gen-check`, and — when `charts/**` changes — `make chart-check` and `make chart-unittest`. No
need to duplicate those locally.
