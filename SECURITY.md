# Security Policy

## Supported versions

Security fixes are provided for the latest released minor version only
(`v0.31.x` at the time of writing). Older releases do not receive fixes.

## Reporting a vulnerability

Do not open a public issue for a vulnerability.

Report it privately through GitHub: open the Security tab of this repository
and choose "Report a vulnerability" (GitHub Private vulnerability reporting).
Reports stay visible to the maintainer only until a fix is published.

Please include:

- the affected version (release tag or image tag);
- what an attacker can do and which permissions the attacker needs;
- reproduction steps or a proof of concept, if you have one.

## Scope

kretto-mcp is an MCP server that calls the kretto HTTP API on behalf of MCP
clients. In scope:

- the MCP transports (stdio and Streamable HTTP): authentication, session
  binding, the tool profiles, the failure rate limiter and the
  `-http-trusted-proxies` handling;
- what reaches the MCP client: tool descriptions, schemas, error texts and the
  data the tools return (for example `kretto_list_actions` returns the Action
  summary only, never the full spec);
- token handling: `KRETTO_TOKEN`, the gate token `-http-auth-token`, the
  forwarded bearer token and the TLS material of the endpoint and of the OTLP
  exporter;
- the tool exposure: a contour or write tool that is registered although the
  configuration does not allow it;
- the Helm chart (`charts/kretto-mcp`).

Out of scope:

- the kretto service itself (report it in the kretto repository);
- a cluster, node or namespace that is already compromised, and a person who
  already has cluster-admin or broad RBAC permissions;
- the MCP client: what an LLM does with the tools it is given is the client's
  policy, not a vulnerability of this server;
- third-party dependencies without a real impact on kretto-mcp — report them
  upstream and link the report.

Examples of in-scope issues: a request with a foreign `Mcp-Session-Id` reaching
another caller's session; a write tool registered although only a read-only
contour was configured; a token or a secret kretto response body written to the
logs or to the MCP client; the failure limiter bypassed with a forwarded
address.

## What to expect

This is a single-maintainer project: reports are handled on a best-effort
basis, without an SLA and without a guaranteed fix timeline. If the report is
confirmed, a fix is prepared and released, and the reporter is credited in the
release notes unless they prefer otherwise. Reports remain private until the
fix is published.
