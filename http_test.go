package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace"

	conf "kretto-mcp/config"
	"kretto-mcp/internal/kretto"
	"kretto-mcp/internal/testutil"
	"kretto-mcp/log"
)

// TestHTTPHandler_RefusalLogsTraceID checks that the HTTP-layer logs carry the trace of their
// request: a rejected request (401) is logged with the trace_id of the POST /mcp span, so the
// refusal can be found in the trace of the call
func TestHTTPHandler_RefusalLogsTraceID(t *testing.T) {
	recorder := recordingTracer(t)

	var buf bytes.Buffer
	logger := log.New(log.Options{Level: "info", Encoding: "json", Writer: &buf})

	handler := newHTTPHandler(newTestServer(t, "http://kretto.invalid", ""), nil,
		newHTTPClient(t, "http://kretto.invalid", ""), logger, conf.HTTPConfiguration{AuthToken: "gate-secret"})

	req := httptest.NewRequest(http.MethodPost, mcpEndpointPath, strings.NewReader(initializeBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer wrong-token")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}

	var traceID string
	for _, span := range recorder.Ended() {
		if span.Name() == "POST "+mcpEndpointPath {
			traceID = span.SpanContext().TraceID().String()
		}
	}
	if traceID == "" {
		t.Fatalf("no ended span %q, want the request span", "POST "+mcpEndpointPath)
	}

	if logged := buf.String(); !strings.Contains(logged, `"trace_id":"`+traceID+`"`) {
		t.Errorf("refusal log has no trace_id %s: %s", traceID, logged)
	}
}

// TestHTTPHandler_TracesMcpRequestsAndToolCalls checks the tracing wiring of the HTTP transport:
// every /mcp request gets a server span and a tool call is a child of the request span (its parent
// trace id is one of the POST /mcp spans), while the health probe stays out of the traces.
func TestHTTPHandler_TracesMcpRequestsAndToolCalls(t *testing.T) {
	recorder := recordingTracer(t)

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	mcpServer := httptest.NewServer(newHTTPHandler(
		newTestServer(t, krettoServer.URL, "sk-configured"), nil,
		newHTTPClient(t, krettoServer.URL, "sk-configured"), log.Nop(), conf.HTTPConfiguration{}))
	t.Cleanup(mcpServer.Close)

	resp, err := http.Get(mcpServer.URL + healthEndpointPath)
	if err != nil {
		t.Fatalf("health request: %v", err)
	}
	resp.Body.Close()

	session := connectHTTP(t, mcpServer.URL+mcpEndpointPath, nil)
	t.Cleanup(func() { _ = session.Close() })

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	requestTraceIDs := map[trace.TraceID]bool{}
	toolSpanFound := false
	for _, span := range recorder.Ended() {
		switch span.Name() {
		case "POST " + mcpEndpointPath:
			requestTraceIDs[span.SpanContext().TraceID()] = true

		case "tool " + toolGetExecution:
			toolSpanFound = true
			parent := span.Parent()
			if !parent.IsValid() {
				t.Errorf("tool span has no parent, want the POST %s request span", mcpEndpointPath)

				continue
			}
			if !requestTraceIDs[parent.TraceID()] {
				t.Errorf("tool span parent trace id = %s, want one of the POST %s spans", parent.TraceID(), mcpEndpointPath)
			}

		case "GET " + healthEndpointPath:
			t.Errorf("the health probe is traced, want it to stay out of the traces")
		}
	}

	if len(requestTraceIDs) == 0 {
		t.Errorf("no POST %s span ended: the /mcp handler is not wrapped with tracing.NewHandler", mcpEndpointPath)
	}
	if !toolSpanFound {
		t.Errorf("no ended span %q", "tool "+toolGetExecution)
	}
}

// initializeBody and initializedBody are the raw MCP messages the session binding test sends
const (
	initializeBody     = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"hijack-test","version":"1"}}}`
	initializedBody    = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	mcpProtocolVersion = "2025-06-18"
)

// authTransport adds the Authorization header to every request of the MCP HTTP client: the SDK
// transport has no header option, so the test wraps the round tripper
type authTransport struct {
	token string
	base  http.RoundTripper
}

func (t authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token == "" {
		return t.base.RoundTrip(req)
	}

	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)

	return t.base.RoundTrip(clone)
}

// authClient returns an HTTP client that presents the given bearer token on every request; an
// empty token keeps the requests anonymous
func authClient(token string) *http.Client {
	return &http.Client{Transport: authTransport{token: token, base: http.DefaultTransport}}
}

// openHTTP connects to the Streamable HTTP endpoint and returns the error instead of failing the
// test, so the rejection cases can assert it
func openHTTP(endpoint string, httpClient *http.Client) (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	transport := &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: httpClient}

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)

	return client.Connect(ctx, transport, nil)
}

// connectHTTP opens an MCP session to the Streamable HTTP endpoint and fails the test when the
// connection is rejected
func connectHTTP(t *testing.T, endpoint string, httpClient *http.Client) *mcp.ClientSession {
	t.Helper()

	session, err := openHTTP(endpoint, httpClient)
	if err != nil {
		t.Fatalf("HTTP connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	return session
}

// newHTTPClient creates the kretto client of the HTTP tests: the token is the fallback identity
// of the server, the per-request token comes from the MCP HTTP request
func newHTTPClient(t *testing.T, baseURL, token string) *kretto.Client {
	t.Helper()

	client, err := kretto.NewClient(baseURL, token)
	if err != nil {
		t.Fatalf("kretto.NewClient: %v", err)
	}

	return client
}

// TestHTTPTransport_ServesToolsAndCallsTool checks the Streamable HTTP transport end to end: an
// MCP client connects over HTTP, lists the tools and calls one, and the health probe answers 200.
// The transport is the only thing a remote agent sees, so a break here loses the whole server.
func TestHTTPTransport_ServesToolsAndCallsTool(t *testing.T) {
	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	mcpServer := httptest.NewServer(newHTTPHandler(
		newTestServer(t, krettoServer.URL, "sk-configured"), nil,
		newHTTPClient(t, krettoServer.URL, "sk-configured"), log.Nop(), conf.HTTPConfiguration{}))
	t.Cleanup(mcpServer.Close)

	resp, err := http.Get(mcpServer.URL + healthEndpointPath)
	if err != nil {
		t.Fatalf("health request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("health status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	session := connectHTTP(t, mcpServer.URL+mcpEndpointPath, nil)

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if findTool(tools.Tools, toolGetExecution) == nil {
		t.Fatalf("tool %s is not listed over HTTP", toolGetExecution)
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}
	if got := textOf(res); !strings.Contains(got, "Succeeded") {
		t.Errorf("tool content does not contain the execution status: %q", got)
	}
}

// TestHTTPTransport_AuthTokenGate checks the endpoint gate: with -http-auth-token set the MCP
// endpoint accepts only requests that present that token, and the kretto calls keep using the
// configured kretto token, so the gate token never leaves the server.
func TestHTTPTransport_AuthTokenGate(t *testing.T) {
	var gotKrettoAuth string

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKrettoAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	cfg := conf.HTTPConfiguration{AuthToken: "gate-secret"}
	mcpServer := httptest.NewServer(newHTTPHandler(
		newTestServer(t, krettoServer.URL, "sk-configured"), nil,
		newHTTPClient(t, krettoServer.URL, "sk-configured"), log.Nop(), cfg))
	t.Cleanup(mcpServer.Close)

	for _, token := range []string{"", "wrong-secret"} {
		if _, err := openHTTP(mcpServer.URL+mcpEndpointPath, authClient(token)); err == nil {
			t.Errorf("token %q: expected a connection error, got nil", token)
		}
	}

	session := connectHTTP(t, mcpServer.URL+mcpEndpointPath, authClient("gate-secret"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotKrettoAuth != "Bearer sk-configured" {
		t.Errorf("kretto Authorization = %q, want %q", gotKrettoAuth, "Bearer sk-configured")
	}
}

// TestHTTPTransport_StaticTokenIgnoresClientHeader checks that without -http-forward-token a
// client-supplied Authorization header cannot replace the configured kretto token: the header
// belongs to the endpoint, and honouring it would let any caller pick the kretto identity.
func TestHTTPTransport_StaticTokenIgnoresClientHeader(t *testing.T) {
	var gotKrettoAuth string

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKrettoAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	mcpServer := httptest.NewServer(newHTTPHandler(
		newTestServer(t, krettoServer.URL, "sk-configured"), nil,
		newHTTPClient(t, krettoServer.URL, "sk-configured"), log.Nop(), conf.HTTPConfiguration{}))
	t.Cleanup(mcpServer.Close)

	session := connectHTTP(t, mcpServer.URL+mcpEndpointPath, authClient("sk-client"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotKrettoAuth != "Bearer sk-configured" {
		t.Errorf("kretto Authorization = %q, want the configured token %q", gotKrettoAuth, "Bearer sk-configured")
	}
}

// TestHTTPTransport_ForwardToken checks -http-forward-token: the bearer token of the MCP HTTP
// request becomes the kretto token of that call, so kretto sees the named token of each caller;
// a request without a token is rejected by the endpoint itself.
func TestHTTPTransport_ForwardToken(t *testing.T) {
	var gotKrettoAuth string

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKrettoAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	cfg := conf.HTTPConfiguration{ForwardToken: true}
	mcpServer := httptest.NewServer(newHTTPHandler(
		newTestServer(t, krettoServer.URL, "sk-configured"), nil,
		newHTTPClient(t, krettoServer.URL, "sk-configured"), log.Nop(), cfg))
	t.Cleanup(mcpServer.Close)

	if _, err := openHTTP(mcpServer.URL+mcpEndpointPath, authClient("")); err == nil {
		t.Error("expected a connection error without a bearer token")
	}

	session := connectHTTP(t, mcpServer.URL+mcpEndpointPath, authClient("sk-client"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotKrettoAuth != "Bearer sk-client" {
		t.Errorf("kretto Authorization = %q, want the caller token %q", gotKrettoAuth, "Bearer sk-client")
	}
}

// TestHTTPTransport_ToolProfiles checks the per-client tool exposure of the HTTP transport:
// -http-tool-profiles selects the MCP server of a session by the kretto API client name resolved
// from the bearer token via GET /api/v1/auth/status. The contract: a client with a profile gets
// its own tools, a client without one the default exposure, an unknown token is rejected (401)
// and kretto without authentication falls back to the default exposure.
func TestHTTPTransport_ToolProfiles(t *testing.T) {
	const (
		readOnlyTools = 6
		fullTools     = 11
		execOnlyTools = 1
	)

	cases := []struct {
		name       string
		token      string
		authStatus string
		wantTools  int
		wantDenied bool
	}{
		{
			name:       "a profile opens the write tools of its client",
			token:      "sk-rw",
			authStatus: `{"enabled":true,"authenticated":true,"method":"bearer","username":"mcp-rw"}`,
			wantTools:  fullTools,
		},
		{
			name:       "a profile narrows the exposure of its client",
			token:      "sk-exec",
			authStatus: `{"enabled":true,"authenticated":true,"method":"bearer","username":"mcp-exec"}`,
			wantTools:  execOnlyTools,
		},
		{
			name:       "a client without a profile gets the default exposure",
			token:      "sk-other",
			authStatus: `{"enabled":true,"authenticated":true,"method":"bearer","username":"other"}`,
			wantTools:  readOnlyTools,
		},
		{
			name:       "kretto without authentication falls back to the default exposure",
			token:      "sk-any",
			authStatus: `{"enabled":false,"authenticated":true}`,
			wantTools:  readOnlyTools,
		},
		{
			name:       "an unknown token is rejected",
			token:      "sk-bad",
			authStatus: `{"enabled":true,"authenticated":false}`,
			wantDenied: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuthStatusAuth, gotExecutionAuth string

			krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				switch r.URL.Path {
				case "/api/v1/auth/status":
					gotAuthStatusAuth = r.Header.Get("Authorization")
					_, _ = w.Write([]byte(tc.authStatus))
				default:
					gotExecutionAuth = r.Header.Get("Authorization")
					_, _ = w.Write([]byte(executionPayload))
				}
			}))
			t.Cleanup(krettoServer.Close)

			client := newHTTPClient(t, krettoServer.URL, "sk-configured")
			readOnly := conf.ToolsConfiguration{Contours: conf.AllContours()}
			profiles := map[string]*mcp.Server{
				"mcp-rw":   newServer(client, log.Nop(), fullToolExposure()),
				"mcp-exec": newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: []string{conf.ContourExecutions}}),
			}

			cfg := conf.HTTPConfiguration{ForwardToken: true}
			mcpServer := httptest.NewServer(newHTTPHandler(newServer(client, log.Nop(), readOnly), profiles, client, log.Nop(), cfg))
			t.Cleanup(mcpServer.Close)

			if tc.wantDenied {
				session, err := openHTTP(mcpServer.URL+mcpEndpointPath, authClient(tc.token))
				if err == nil {
					// an unexpected session must be closed before the test fails, or the open stream
					// blocks httptest.Server.Close until the test timeout
					_ = session.Close()
					t.Fatal("expected a connection error, got nil")
				}

				return
			}

			session := connectHTTP(t, mcpServer.URL+mcpEndpointPath, authClient(tc.token))

			tools, err := session.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			if len(tools.Tools) != tc.wantTools {
				t.Errorf("tools = %d, want %d", len(tools.Tools), tc.wantTools)
			}

			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      toolGetExecution,
				Arguments: map[string]any{"id": "task-1"},
			})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError {
				t.Fatalf("tool returned an error: %v", res.Content)
			}

			for _, got := range []string{gotAuthStatusAuth, gotExecutionAuth} {
				if got != "Bearer "+tc.token {
					t.Errorf("kretto Authorization = %q, want the caller token %q", got, "Bearer "+tc.token)
				}
			}
		})
	}
}

// postRawMCP sends one JSON-RPC message to the MCP endpoint and returns the HTTP status and the
// Mcp-Session-Id response header; the raw call is what lets a test act as another client
func postRawMCP(t *testing.T, endpoint, token, sessionID, body string) (int, string) {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
		req.Header.Set("Mcp-Protocol-Version", mcpProtocolVersion)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post MCP message: %v", err)
	}
	resp.Body.Close()

	return resp.StatusCode, resp.Header.Get("Mcp-Session-Id")
}

// TestHTTPTransport_SessionBoundToIdentity checks SR-1: an MCP session belongs to the caller that
// created it. A request that carries the session id of another caller must be rejected with 403
// even when its own bearer token is valid, otherwise a leaked Mcp-Session-Id would open the tool
// profile of the session owner. The identity is the kretto API client name, or the token
// fingerprint when the token has no name (kretto without authentication).
func TestHTTPTransport_SessionBoundToIdentity(t *testing.T) {
	cases := []struct {
		name       string
		authStatus func(token string) string
	}{
		{
			name: "different API client names",
			authStatus: func(token string) string {
				clientName := "mcp-ro"
				if token == "sk-b" {
					clientName = "mcp-rw"
				}

				return `{"enabled":true,"authenticated":true,"method":"bearer","username":"` + clientName + `"}`
			},
		},
		{
			name: "tokens without a name differ by their fingerprint",
			authStatus: func(string) string {
				return `{"enabled":false,"authenticated":true}`
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.URL.Path == "/api/v1/auth/status" {
					_, _ = w.Write([]byte(tc.authStatus(bearerToken(r.Header))))

					return
				}

				_, _ = w.Write([]byte(executionPayload))
			}))
			t.Cleanup(krettoServer.Close)

			client := newHTTPClient(t, krettoServer.URL, "")
			profiles := map[string]*mcp.Server{
				"mcp-rw": newServer(client, log.Nop(), fullToolExposure()),
			}

			cfg := conf.HTTPConfiguration{ForwardToken: true}
			readOnly := newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: conf.AllContours()})
			mcpServer := httptest.NewServer(newHTTPHandler(readOnly, profiles, client, log.Nop(), cfg))
			t.Cleanup(mcpServer.Close)

			endpoint := mcpServer.URL + mcpEndpointPath

			status, sessionID := postRawMCP(t, endpoint, "sk-a", "", initializeBody)
			if status != http.StatusOK {
				t.Fatalf("initialize status = %d, want %d", status, http.StatusOK)
			}
			if sessionID == "" {
				t.Fatal("initialize did not return an Mcp-Session-Id")
			}

			if status, _ := postRawMCP(t, endpoint, "sk-a", sessionID, initializedBody); status != http.StatusAccepted {
				t.Errorf("owner request status = %d, want %d", status, http.StatusAccepted)
			}

			if status, _ := postRawMCP(t, endpoint, "sk-b", sessionID, initializedBody); status != http.StatusForbidden {
				t.Errorf("foreign request status = %d, want %d", status, http.StatusForbidden)
			}
		})
	}
}

// TestHTTPTransport_ForwardRejectsInvalidToken checks that in the forward mode an invalid bearer
// token is rejected by the endpoint itself (401) even without tool profiles: otherwise any
// non-empty token would open a session with the default tool exposure.
func TestHTTPTransport_ForwardRejectsInvalidToken(t *testing.T) {
	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Path == "/api/v1/auth/status" {
			_, _ = w.Write([]byte(`{"enabled":true,"authenticated":false}`))

			return
		}

		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	client := newHTTPClient(t, krettoServer.URL, "")
	server := newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: conf.AllContours()})
	mcpServer := httptest.NewServer(newHTTPHandler(server, nil, client, log.Nop(), conf.HTTPConfiguration{ForwardToken: true}))
	t.Cleanup(mcpServer.Close)

	if _, err := openHTTP(mcpServer.URL+mcpEndpointPath, authClient("sk-bad")); err == nil {
		t.Fatal("expected a connection error for an invalid token, got nil")
	}
}

// TestHTTPTransport_IdleSessionExpires checks SR-3: an MCP session that stays idle longer than
// -http-session-timeout is closed by the transport, so a leaked but unused session id stops
// working (404 session not found) and the server does not keep dead sessions forever.
func TestHTTPTransport_IdleSessionExpires(t *testing.T) {
	const sessionTimeout = 30 * time.Millisecond

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	client := newHTTPClient(t, krettoServer.URL, "")
	server := newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: conf.AllContours()})
	cfg := conf.HTTPConfiguration{SessionTimeout: sessionTimeout}
	mcpServer := httptest.NewServer(newHTTPHandler(server, nil, client, log.Nop(), cfg))
	t.Cleanup(mcpServer.Close)

	endpoint := mcpServer.URL + mcpEndpointPath

	status, sessionID := postRawMCP(t, endpoint, "", "", initializeBody)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize status = %d, session id = %q, want 200 and a session id", status, sessionID)
	}

	if status, _ := postRawMCP(t, endpoint, "", sessionID, initializedBody); status != http.StatusAccepted {
		t.Fatalf("request right after initialize status = %d, want %d", status, http.StatusAccepted)
	}

	// The SDK restarts the idle timer after every request, so the wait has to exceed the timeout
	time.Sleep(10 * sessionTimeout)

	if status, _ := postRawMCP(t, endpoint, "", sessionID, initializedBody); status != http.StatusNotFound {
		t.Errorf("status after the idle timeout = %d, want %d (session not found)", status, http.StatusNotFound)
	}
}

// TestHTTPTransport_AuthFailureLimiter checks the brute-force guard of the MCP endpoint: after the
// configured number of rejected tokens the address gets 429 with Retry-After even with a valid
// token, and the window expiry lets the address in again.
func TestHTTPTransport_AuthFailureLimiter(t *testing.T) {
	previousLimit, previousWindow := authFailureLimit, authFailureWindow
	authFailureLimit, authFailureWindow = 3, 60*time.Millisecond
	t.Cleanup(func() {
		authFailureLimit, authFailureWindow = previousLimit, previousWindow
	})

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	client := newHTTPClient(t, krettoServer.URL, "")
	server := newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: conf.AllContours()})
	cfg := conf.HTTPConfiguration{AuthToken: "gate-secret"}
	mcpServer := httptest.NewServer(newHTTPHandler(server, nil, client, log.Nop(), cfg))
	t.Cleanup(mcpServer.Close)

	endpoint := mcpServer.URL + mcpEndpointPath

	for i := 1; i <= authFailureLimit; i++ {
		if status, _ := postRawMCP(t, endpoint, "wrong-secret", "", initializeBody); status != http.StatusUnauthorized {
			t.Fatalf("rejected request %d status = %d, want %d", i, status, http.StatusUnauthorized)
		}
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(initializeBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer gate-secret")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("blocked request: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("blocked request status = %d, want %d", resp.StatusCode, http.StatusTooManyRequests)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("429 response has no Retry-After header")
	}

	// The window expiry lets the valid gate token in again
	time.Sleep(2 * authFailureWindow)

	if status, _ := postRawMCP(t, endpoint, "gate-secret", "", initializeBody); status != http.StatusOK {
		t.Errorf("request after the window status = %d, want %d", status, http.StatusOK)
	}
}

// TestHTTPTransport_AuthFailureLimiterTrustedProxy checks that behind a trusted reverse proxy the
// rate limiter counts failures per forwarded client address, not per proxy: one client that ran
// out of attempts must not lock out the other clients behind the same proxy.
func TestHTTPTransport_AuthFailureLimiterTrustedProxy(t *testing.T) {
	previousLimit, previousWindow := authFailureLimit, authFailureWindow
	authFailureLimit, authFailureWindow = 3, time.Minute
	t.Cleanup(func() {
		authFailureLimit, authFailureWindow = previousLimit, previousWindow
	})

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	client := newHTTPClient(t, krettoServer.URL, "")
	server := newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: conf.AllContours()})
	cfg := conf.HTTPConfiguration{
		AuthToken:      "gate-secret",
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
	}
	mcpServer := httptest.NewServer(newHTTPHandler(server, nil, client, log.Nop(), cfg))
	t.Cleanup(mcpServer.Close)

	endpoint := mcpServer.URL + mcpEndpointPath

	post := func(forwardedFor, token string) int {
		t.Helper()

		req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(initializeBody))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		if forwardedFor != "" {
			req.Header.Set("X-Forwarded-For", forwardedFor)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post MCP message: %v", err)
		}
		resp.Body.Close()

		return resp.StatusCode
	}

	for i := 1; i <= authFailureLimit; i++ {
		if status := post("203.0.113.7", "wrong-secret"); status != http.StatusUnauthorized {
			t.Fatalf("rejected request %d status = %d, want %d", i, status, http.StatusUnauthorized)
		}
	}

	if status := post("203.0.113.7", "gate-secret"); status != http.StatusTooManyRequests {
		t.Errorf("blocked client status = %d, want %d", status, http.StatusTooManyRequests)
	}

	if status := post("203.0.113.8", "gate-secret"); status != http.StatusOK {
		t.Errorf("other client behind the same proxy status = %d, want %d", status, http.StatusOK)
	}
}

// TestHTTPTransport_ResolverCache checks that the token to API client name cache works: a second
// request with the same bearer token does not ask kretto auth/status again, while a new token does.
func TestHTTPTransport_ResolverCache(t *testing.T) {
	authCalls := 0

	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Path == "/api/v1/auth/status" {
			authCalls++

			_, _ = w.Write([]byte(`{"enabled":true,"authenticated":true,"method":"bearer","username":"mcp-ro"}`))

			return
		}

		_, _ = w.Write([]byte(executionPayload))
	}))
	t.Cleanup(krettoServer.Close)

	client := newHTTPClient(t, krettoServer.URL, "")
	server := newServer(client, log.Nop(), conf.ToolsConfiguration{Contours: conf.AllContours()})
	mcpServer := httptest.NewServer(newHTTPHandler(server, nil, client, log.Nop(), conf.HTTPConfiguration{ForwardToken: true}))
	t.Cleanup(mcpServer.Close)

	endpoint := mcpServer.URL + mcpEndpointPath

	status, sessionID := postRawMCP(t, endpoint, "sk-1", "", initializeBody)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize status = %d, session id = %q, want 200 and a session id", status, sessionID)
	}

	if status, _ := postRawMCP(t, endpoint, "sk-1", sessionID, initializedBody); status != http.StatusAccepted {
		t.Fatalf("second request with the same token status = %d, want %d", status, http.StatusAccepted)
	}

	if authCalls != 1 {
		t.Errorf("auth/status calls for one token = %d, want 1 (the answer is cached)", authCalls)
	}

	if status, _ := postRawMCP(t, endpoint, "sk-2", "", initializeBody); status != http.StatusOK {
		t.Fatalf("initialize with a new token status = %d, want %d", status, http.StatusOK)
	}

	if authCalls != 2 {
		t.Errorf("auth/status calls after a new token = %d, want 2", authCalls)
	}
}

// serverLeafCertificate dials the HTTPS endpoint and returns the DER bytes of the certificate the
// server presented, so a test can compare it with the certificate written to the files
func serverLeafCertificate(t *testing.T, addr string) []byte {
	t.Helper()

	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatalf("TLS dial %s: %v", addr, err)
	}
	defer conn.Close()

	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		t.Fatal("the server presented no certificate")
	}

	return certs[0].Raw
}

// certificateDER returns the DER bytes of the first certificate of a PEM file
func certificateDER(t *testing.T, certPEM []byte) []byte {
	t.Helper()

	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("no PEM block in the certificate")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}

	return cert.Raw
}

// TestHTTPTransport_TLSServesAndRotates checks the HTTPS mode of the MCP endpoint
// (-http-tls-cert/-http-tls-key): a client that trusts the CA completes the handshake and works
// over TLS (the health probe and the MCP tools), a client without the CA is rejected, and a
// rotated certificate is served on the next handshake without a restart (the watcher re-reads the
// files). HTTPS is the transport protection the product gives itself, so a break here either
// exposes the endpoint traffic or takes the endpoint down.
func TestHTTPTransport_TLSServesAndRotates(t *testing.T) {
	dir := t.TempDir()
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, dir, false)
	testutil.WriteTestCertificates(t, dir, certPEM, keyPEM)
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	tlsConfig, stopReload, err := newMCPTLSConfig(ctx, certFile, keyFile, 20*time.Millisecond, log.Nop())
	if err != nil {
		t.Fatalf("newMCPTLSConfig: %v", err)
	}
	t.Cleanup(stopReload)

	handler := newHTTPHandler(newTestServer(t, "http://kretto.invalid", ""), nil,
		newHTTPClient(t, "http://kretto.invalid", ""), log.Nop(), conf.HTTPConfiguration{})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	srv := &http.Server{Handler: handler, TLSConfig: tlsConfig, ReadHeaderTimeout: httpReadHeaderTimeout}
	go func() { _ = srv.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })

	baseURL := "https://" + listener.Addr().String()

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("the test certificate is not a CA")
	}

	trusted := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}

	resp, err := trusted.Get(baseURL + healthEndpointPath)
	if err != nil {
		t.Fatalf("health request over TLS: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("health status = %d, want 200", resp.StatusCode)
	}

	session := connectHTTP(t, baseURL+mcpEndpointPath, trusted)
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools over TLS: %v", err)
	}
	if findTool(tools.Tools, toolGetExecution) == nil {
		t.Errorf("kretto_get_execution is not listed over TLS: %d tools", len(tools.Tools))
	}

	untrusted := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}}
	if _, err := openHTTP(baseURL+mcpEndpointPath, untrusted); err == nil {
		t.Fatal("a client that does not trust the CA connected, want a handshake error")
	}

	// Rotation: the files change, the watcher re-reads them and the next handshake serves the new
	// certificate — no restart of the server
	rotatedPEM, rotatedKeyPEM := testutil.GenerateTestCertificates(t, dir, false)
	want := certificateDER(t, rotatedPEM)
	testutil.WriteTestCertificates(t, dir, rotatedPEM, rotatedKeyPEM)

	deadline := time.Now().Add(5 * time.Second)
	for {
		if bytes.Equal(serverLeafCertificate(t, listener.Addr().String()), want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rotated certificate is not served after the files changed")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// TestMCPTLSConfig_MissingCertificate checks the fail-fast startup of the HTTPS mode: a missing
// certificate file stops the server with a clear error instead of letting every handshake fail.
func TestMCPTLSConfig_MissingCertificate(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")

	_, _, err := newMCPTLSConfig(context.Background(), missing+".crt", missing+".key", time.Second, log.Nop())
	if err == nil {
		t.Fatal("expected an error for a missing certificate, got nil")
	}
	if !strings.Contains(err.Error(), "MCP TLS") {
		t.Errorf("error = %q, want it to mention MCP TLS", err)
	}
}

// TestHTTPTransport_Stateless checks the sessionless mode of the MCP HTTP endpoint
// (-http-stateless): no Mcp-Session-Id is issued or required, so any replica behind a plain load
// balancer can serve every request, a stale session id is ignored, GET /mcp (the standalone SSE
// stream) answers 405 with Allow: POST, the Go SDK client works without a session, and the write
// audit falls back to the User-Agent header because the session no longer carries the client
// identity.
func TestHTTPTransport_Stateless(t *testing.T) {
	krettoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasPrefix(r.URL.Path, "/api/v1/executions/") {
			_, _ = w.Write([]byte(executionPayload))

			return
		}

		_, _ = w.Write([]byte(`""`))
	}))
	t.Cleanup(krettoServer.Close)

	var buf bytes.Buffer
	logger := log.New(log.Options{Level: "info", Encoding: "json", Writer: &buf})

	client := newHTTPClient(t, krettoServer.URL, "")
	server := newServer(client, logger, fullToolExposure())
	mcpServer := httptest.NewServer(newHTTPHandler(server, nil, client, logger, conf.HTTPConfiguration{Stateless: true}))
	t.Cleanup(mcpServer.Close)

	endpoint := mcpServer.URL + mcpEndpointPath

	status, sessionID := postRawMCP(t, endpoint, "", "", initializeBody)
	if status != http.StatusOK {
		t.Fatalf("initialize status = %d, want %d", status, http.StatusOK)
	}
	if sessionID != "" {
		t.Errorf("initialize returned Mcp-Session-Id %q, want none in the stateless mode", sessionID)
	}

	toolsListBody := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	if status, _ := postRawMCP(t, endpoint, "", "", toolsListBody); status != http.StatusOK {
		t.Errorf("tools/list without a session status = %d, want %d", status, http.StatusOK)
	}

	if status, _ := postRawMCP(t, endpoint, "", "stale-session-id", toolsListBody); status != http.StatusOK {
		t.Errorf("tools/list with a stale session id status = %d, want %d", status, http.StatusOK)
	}

	getReq, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatalf("new GET request: %v", err)
	}
	getReq.Header.Set("Accept", "application/json, text/event-stream")

	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatalf("GET /mcp: %v", err)
	}
	getResp.Body.Close()

	if getResp.StatusCode != http.StatusMethodNotAllowed || getResp.Header.Get("Allow") != http.MethodPost {
		t.Errorf("GET /mcp = %d (Allow %q), want %d with Allow: POST",
			getResp.StatusCode, getResp.Header.Get("Allow"), http.StatusMethodNotAllowed)
	}

	// A write tool call goes through without a session; the audit carries the User-Agent header
	// instead of the session client identity
	callReq, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kretto_delete_job","arguments":{"id":"task-1"}}}`))
	if err != nil {
		t.Fatalf("new tools/call request: %v", err)
	}
	callReq.Header.Set("Content-Type", "application/json")
	callReq.Header.Set("Accept", "application/json, text/event-stream")
	callReq.Header.Set("User-Agent", "cr-probe/1.0")

	callResp, err := http.DefaultClient.Do(callReq)
	if err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	callResp.Body.Close()
	if callResp.StatusCode != http.StatusOK {
		t.Fatalf("tools/call without a session status = %d, want %d", callResp.StatusCode, http.StatusOK)
	}

	logged := buf.String()
	if !strings.Contains(logged, `"user_agent":"cr-probe/1.0"`) {
		t.Errorf("audit log has no user_agent field: %s", logged)
	}
	if !strings.Contains(logged, `"client_name":""`) {
		t.Errorf("audit log has no empty client_name in the stateless mode: %s", logged)
	}

	// The Go SDK client works against the sessionless endpoint too
	session := connectHTTP(t, endpoint, nil)
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools over a stateless endpoint: %v", err)
	}
	if findTool(tools.Tools, toolGetExecution) == nil {
		t.Errorf("kretto_get_execution is not listed over a stateless endpoint: %d tools", len(tools.Tools))
	}
}
