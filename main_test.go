package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	conf "kretto-mcp/config"
	"kretto-mcp/internal/kretto"
	"kretto-mcp/internal/metrics"
	"kretto-mcp/log"
	"kretto-mcp/version"
)

// executionPayload is a minimal ExecutionResultResponse the fake kretto answers with.
const executionPayload = `{
	"actionName": "report",
	"deliveryState": "Delivered",
	"duration": "1m30s",
	"executionName": "task-1",
	"id": "task-1",
	"reason": "",
	"startTime": "2026-12-18T01:00:00Z",
	"status": "Succeeded"
}`

// jobPagePayload is a minimal JobPage the fake kretto answers with.
const jobPagePayload = `{
	"items": [
		{"action": "report", "duration": 90, "id": "task-1", "name": "task-1",
		 "parallelism": 1, "state": "Succeeded", "state_kube": "Succeeded",
		 "suspend": false, "terminal": true}
	],
	"page": 2,
	"page_size": 5,
	"total": 11
}`

// jobResponsePayload is a minimal JobResponse the fake kretto answers with.
const jobResponsePayload = `{
	"action": "report",
	"duration": 90,
	"duration_text": "1m30s",
	"id": "task-1",
	"name": "task-1",
	"parallelism": 1,
	"state": "Succeeded",
	"state_kube": "Succeeded",
	"suspend": false,
	"terminal": true
}`

// cronJobPagePayload is a minimal CronJobPage the fake kretto answers with.
const cronJobPagePayload = `{
	"items": [
		{"action": "report", "name": "report", "schedule": "0 * * * *", "state": "Active", "suspend": false}
	],
	"page": 3,
	"page_size": 10,
	"total": 4
}`

// createJobResponsePayload is a minimal CreateJobResponse the fake kretto answers with.
const createJobResponsePayload = `{
	"duplicate": false,
	"id": "task-1",
	"message": "Job successfully added to queue",
	"status": "queued",
	"type": "report"
}`

// runCronJobResponsePayload is a minimal RunCronJobResponse the fake kretto answers with.
const runCronJobResponsePayload = `{
	"cronjob": "report",
	"id": "report-manual-1766000000",
	"message": "CronJob run requested",
	"requestedAt": "2026-12-18T01:00:00Z",
	"status": "ManualRunRequested",
	"type": "report"
}`

// actionSummaryPagePayload is a minimal ActionSummaryPage the fake kretto answers with: the list
// shows the summary view, the domain spec is present only when it is requested with view=full.
const actionSummaryPagePayload = `{
	"items": [
		{"enabled": true, "limit": 5, "manual_run": true, "name": "report",
		 "payload_fields": ["spec.id"], "schedule": "0 * * * *"}
	],
	"page": 1,
	"page_size": 20,
	"total": 3
}`

// actionWithSpecPayload is the ActionSummaryPage the fake kretto answers with for the full view
// (name filter + view=full): the item carries the domain spec next to the summary fields.
const actionWithSpecPayload = `{
	"items": [
		{"enabled": true, "limit": 5, "manual_run": true, "name": "report",
		 "payload_fields": ["spec.id"], "schedule": "0 * * * *",
		 "spec": {"spec": {"container": {"image": "registry.example/report:1.0"}}}}
	],
	"page": 1,
	"page_size": 20,
	"total": 1
}`

// connect opens an MCP session to the server over an in-memory transport (the same protocol as
// stdio, but without processes and pipes).
func connect(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	return session
}

// newTestServer builds the MCP server for the given kretto base URL and a discarding logger.
func newTestServer(t *testing.T, baseURL, token string) *mcp.Server {
	t.Helper()

	return newTestServerWithTools(t, baseURL, token, fullToolExposure())
}

// newTestServerWithTools builds the MCP server with the given tool exposure settings.
func newTestServerWithTools(t *testing.T, baseURL, token string, tools conf.ToolsConfiguration) *mcp.Server {
	t.Helper()

	client, err := kretto.NewClient(baseURL, token)
	if err != nil {
		t.Fatalf("kretto.NewClient: %v", err)
	}

	return newServer(client, log.Nop(), tools)
}

// fullToolExposure opens every contour with its write tools (the server surface under test).
func fullToolExposure() conf.ToolsConfiguration {
	return conf.ToolsConfiguration{
		Contours: conf.AllContours(),
		Write:    conf.AllContours(),
	}
}

// findTool returns the listed MCP tool with the given name, or nil when it is not registered.
func findTool(tools []*mcp.Tool, name string) *mcp.Tool {
	for _, tl := range tools {
		if tl.Name == name {
			return tl
		}
	}

	return nil
}

// TestServer_ListsTools checks the tool registration contract seen by an MCP client for both
// tools: they are listed with non-empty descriptions, the input schemas expose their arguments and
// the output schemas expose the response fields of the specification.
func TestServer_ListsTools(t *testing.T) {
	session := connect(t, newTestServer(t, "http://127.0.0.1:1", ""))

	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	cases := []struct {
		name             string
		inputProperties  []string
		outputProperties []string
	}{
		{
			name:             toolGetExecution,
			inputProperties:  []string{`"id"`},
			outputProperties: []string{`"status"`, `"rejection"`, `"deliveryState"`},
		},
		{
			name:             toolListJobs,
			inputProperties:  []string{`"action"`, `"page"`, `"page_size"`},
			outputProperties: []string{`"items"`, `"total"`},
		},
		{
			name:             toolGetJob,
			inputProperties:  []string{`"id"`},
			outputProperties: []string{`"state"`, `"terminal"`, `"suspend"`},
		},
		{
			name:             toolListCronJobs,
			inputProperties:  []string{`"action"`, `"state"`, `"page"`, `"page_size"`},
			outputProperties: []string{`"items"`, `"total"`},
		},
		{
			name:             toolCreateJob,
			inputProperties:  []string{`"id"`, `"type"`, `"payload"`},
			outputProperties: []string{`"duplicate"`, `"status"`},
		},
		{
			name:             toolDeleteJob,
			inputProperties:  []string{`"id"`},
			outputProperties: []string{`"id"`, `"message"`},
		},
		{
			name:             toolSuspendJob,
			inputProperties:  []string{`"id"`},
			outputProperties: []string{`"id"`, `"message"`},
		},
		{
			name:             toolResumeJob,
			inputProperties:  []string{`"id"`},
			outputProperties: []string{`"id"`, `"message"`},
		},
		{
			name:             toolRunCronJob,
			inputProperties:  []string{`"name"`},
			outputProperties: []string{`"cronjob"`, `"requestedAt"`},
		},
		{
			name:             toolListActions,
			inputProperties:  []string{`"name"`, `"enabled"`, `"page"`, `"page_size"`},
			outputProperties: []string{`"items"`, `"total"`, `"payload_fields"`, `"manual_run"`},
		},
		{
			name:             toolGetAction,
			inputProperties:  []string{`"name"`},
			outputProperties: []string{`"name"`, `"spec"`, `"payload_fields"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := findTool(res.Tools, tc.name)
			if tool == nil {
				t.Fatalf("tool %s is not registered", tc.name)
			}
			if strings.TrimSpace(tool.Description) == "" {
				t.Error("tool description is empty")
			}

			inputSchema, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatalf("marshalling input schema: %v", err)
			}
			for _, property := range tc.inputProperties {
				if !strings.Contains(string(inputSchema), property) {
					t.Errorf("input schema has no %s property: %s", property, inputSchema)
				}
			}

			outputSchema, err := json.Marshal(tool.OutputSchema)
			if err != nil {
				t.Fatalf("marshalling output schema: %v", err)
			}
			for _, property := range tc.outputProperties {
				if !strings.Contains(string(outputSchema), property) {
					t.Errorf("output schema has no %s property: %s", property, outputSchema)
				}
			}
		})
	}
}

// TestServer_OutputSchemasAreObjects checks the MCP contract of tool output schemas: the
// specification allows only an object output schema (structuredContent is an object), so a tool
// must either declare an object schema or no schema at all. This is the F97 guard: a single
// non-object output schema makes a strict client (Cline, zod) drop the whole tools/list answer,
// which hides every tool of the server, not just the offending one.
func TestServer_OutputSchemasAreObjects(t *testing.T) {
	session := connect(t, newTestServer(t, "http://127.0.0.1:1", ""))

	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) == 0 {
		t.Fatal("no tools are listed")
	}

	for _, tool := range res.Tools {
		if tool.OutputSchema == nil {
			continue
		}

		raw, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatalf("tool %s: marshalling output schema: %v", tool.Name, err)
		}

		var schema struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("tool %s: decoding output schema: %v", tool.Name, err)
		}
		if schema.Type != "object" {
			t.Errorf("tool %s: outputSchema.type = %q, want \"object\" (schema: %s)", tool.Name, schema.Type, raw)
		}
	}
}

// TestServer_CallGetExecution_ReturnsStructuredResult checks the happy path end to end: the tool
// calls GET /api/v1/executions/{id} and returns the decoded execution result to the agent both as
// structured content and as JSON text.
func TestServer_CallGetExecution_ReturnsStructuredResult(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/executions/task-1" {
			t.Errorf("unexpected request path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, "sk-token"))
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

	var decoded map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded["id"] != "task-1" || decoded["status"] != "Succeeded" {
		t.Errorf("decoded content = %v, want id=task-1 status=Succeeded", decoded)
	}
	if res.StructuredContent == nil {
		t.Error("structured content is empty")
	}
}

// TestServer_CallGetExecution_NotFoundIsToolError checks the error mapping seen by the agent: a
// kretto 404 comes back as a tool error (IsError) whose text carries the HTTP status, so the agent
// can tell "no such task" from a transport failure.
func TestServer_CallGetExecution_NotFoundIsToolError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"Not Found","message":"Execution not found","code":404}`))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error (IsError), got: %v", res.Content)
	}
	if got := textOf(res); !strings.Contains(got, "404") {
		t.Errorf("error text does not contain HTTP status 404: %q", got)
	}
}

// TestServer_CallGetExecution_EmptyIDRejected checks input validation: an empty id is rejected by
// the tool itself and no HTTP request is sent to kretto.
func TestServer_CallGetExecution_EmptyIDRejected(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": ""},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Errorf("expected an error: an empty id must not pass validation")
	}
	if called {
		t.Error("no request to kretto must be made for invalid input")
	}
}

// TestServer_CallListJobs_PassesFilters checks the list jobs flow: the agent arguments become the
// query string of GET /api/v1/jobs and the decoded JobPage goes back as structured content.
func TestServer_CallListJobs_PassesFilters(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(jobPagePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, "sk-token"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolListJobs,
		Arguments: map[string]any{
			"action":    "report",
			"page":      2,
			"page_size": 5,
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotPath != "/api/v1/jobs" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/jobs")
	}
	if want := "action=report&page=2&page_size=5"; gotQuery != want {
		t.Errorf("query = %q, want %q", gotQuery, want)
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded["total"] != float64(11) {
		t.Errorf("decoded total = %v, want 11", decoded["total"])
	}
	if res.StructuredContent == nil {
		t.Error("structured content is empty")
	}
}

// TestServer_CallListJobs_NegativePagingRejected checks input validation: a negative page or
// page_size is rejected by the tool itself and no HTTP request is sent to kretto.
func TestServer_CallListJobs_NegativePagingRejected(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items": [], "page": 1, "page_size": 20, "total": 0}`))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolListJobs,
		Arguments: map[string]any{"page": -1},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Errorf("expected an error: a negative page must not pass validation")
	}
	if called {
		t.Error("no request to kretto must be made for invalid input")
	}
}

// TestServer_CallGetJob_ReturnsJob checks the get job flow: the tool calls GET /api/v1/jobs/{id}
// and returns the decoded live job state as structured content.
func TestServer_CallGetJob_ReturnsJob(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(jobResponsePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, "sk-token"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetJob,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotPath != "/api/v1/jobs/task-1" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/jobs/task-1")
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded["state"] != "Succeeded" || decoded["terminal"] != true {
		t.Errorf("decoded content = %v, want state=Succeeded terminal=true", decoded)
	}
}

// TestServer_CallListCronJobs_PassesFilters checks the list cron jobs flow: the agent arguments
// become the query string of GET /api/v1/cronjobs and the decoded CronJobPage goes back as
// structured content.
func TestServer_CallListCronJobs_PassesFilters(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(cronJobPagePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolListCronJobs,
		Arguments: map[string]any{
			"action": "report",
			"state":  "Active",
			"page":   3,
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotPath != "/api/v1/cronjobs" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/cronjobs")
	}
	if want := "action=report&state=Active&page=3"; gotQuery != want {
		t.Errorf("query = %q, want %q", gotQuery, want)
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded["total"] != float64(4) {
		t.Errorf("decoded total = %v, want 4", decoded["total"])
	}
}

// TestServer_CallCreateJob_PostsTask checks the write flow: the tool POSTs the task as JSON to
// /api/v1/jobs (without source — kretto sets it to api itself) and returns the admission receipt
// as structured content.
func TestServer_CallCreateJob_PostsTask(t *testing.T) {
	var gotMethod, gotPath, gotContentType string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decoding request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(createJobResponsePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, "sk-token"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCreateJob,
		Arguments: map[string]any{
			"id":      "task-1",
			"type":    "report",
			"user_id": "agent-1",
			"payload": map[string]any{"rows": 10},
			"meta":    map[string]any{"origin": "mcp"},
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want %q", gotMethod, http.MethodPost)
	}
	if gotPath != "/api/v1/jobs" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/jobs")
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want %q", gotContentType, "application/json")
	}

	if gotBody["id"] != "task-1" || gotBody["type"] != "report" || gotBody["user_id"] != "agent-1" {
		t.Errorf("request body = %v, want id=task-1 type=report user_id=agent-1", gotBody)
	}
	if _, ok := gotBody["source"]; ok {
		t.Error("request body must not carry source: kretto sets it to api itself")
	}
	if payload, ok := gotBody["payload"].(map[string]any); !ok || payload["rows"] != float64(10) {
		t.Errorf("request payload = %v, want {rows: 10}", gotBody["payload"])
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded["status"] != "queued" || decoded["duplicate"] != false {
		t.Errorf("decoded content = %v, want status=queued duplicate=false", decoded)
	}
	if res.StructuredContent == nil {
		t.Error("structured content is empty")
	}
}

// TestServer_CallCreateJob_EmptyTypeRejected checks input validation: an empty Action name is
// rejected by the tool itself and no HTTP request is sent to kretto.
func TestServer_CallCreateJob_EmptyTypeRejected(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(createJobResponsePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolCreateJob,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Errorf("expected an error: an empty type must not pass validation")
	}
	if called {
		t.Error("no request to kretto must be made for invalid input")
	}
}

// TestServer_CallCreateJob_ConflictIsToolError checks the write refusal contract: a 409 id_reused
// from kretto reaches the agent as a tool error whose text carries the machine-readable reason.
func TestServer_CallCreateJob_ConflictIsToolError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"Conflict","message":"id is already used by another action","code":409,"reason":"id_reused"}`))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolCreateJob,
		Arguments: map[string]any{"id": "task-1", "type": "report"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error (IsError), got: %v", res.Content)
	}
	if got := textOf(res); !strings.Contains(got, "id_reused") {
		t.Errorf("error text does not contain the reason id_reused: %q", got)
	}
}

// TestServer_CallCreateJob_LogsClientAudit checks the audit contract of the write tool: a
// successful call is logged at info level with the MCP client name and version, because the
// kretto Bearer token is anonymous and the MCP layer is the only place that knows the caller.
func TestServer_CallCreateJob_LogsClientAudit(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(createJobResponsePayload))
	}))
	defer ts.Close()

	client, err := kretto.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("kretto.NewClient: %v", err)
	}

	var buf bytes.Buffer
	logger := log.New(log.Options{Level: "info", Encoding: "json", Writer: &buf})
	session := connect(t, newServer(client, logger, fullToolExposure()))

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolCreateJob,
		Arguments: map[string]any{"id": "task-1", "type": "report"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	logged := buf.String()
	if !strings.Contains(logged, `"client_name":"test-client"`) {
		t.Errorf("log has no client_name audit field: %s", logged)
	}
	if !strings.Contains(logged, `"client_version":"v0.0.1"`) {
		t.Errorf("log has no client_version audit field: %s", logged)
	}
}

// TestServer_CallJobActionTools checks the job control tools wiring: kretto_delete_job,
// kretto_suspend_job and kretto_resume_job reach the right method and path, accept the contract's
// empty-string answer, wrap it into the {id, message} object the output schema declares and do not
// report a tool error.
func TestServer_CallJobActionTools(t *testing.T) {
	cases := []struct {
		name       string
		tool       string
		wantMethod string
		wantPath   string
	}{
		{
			name:       "delete",
			tool:       toolDeleteJob,
			wantMethod: http.MethodDelete,
			wantPath:   "/api/v1/jobs/task-1",
		},
		{
			name:       "suspend",
			tool:       toolSuspendJob,
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/jobs/task-1/suspend",
		},
		{
			name:       "resume",
			tool:       toolResumeJob,
			wantMethod: http.MethodPost,
			wantPath:   "/api/v1/jobs/task-1/resume",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`""`))
			}))
			defer ts.Close()

			session := connect(t, newTestServer(t, ts.URL, "sk-token"))
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      tc.tool,
				Arguments: map[string]any{"id": "task-1"},
			})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError {
				t.Fatalf("tool returned an error: %v", res.Content)
			}

			if gotMethod != tc.wantMethod {
				t.Errorf("method = %q, want %q", gotMethod, tc.wantMethod)
			}
			if gotPath != tc.wantPath {
				t.Errorf("request path = %q, want %q", gotPath, tc.wantPath)
			}

			var out struct {
				ID      string `json:"id"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(textOf(res)), &out); err != nil {
				t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
			}
			if out.ID != "task-1" {
				t.Errorf("output id = %q, want %q", out.ID, "task-1")
			}
		})
	}
}

// TestServer_CallSuspendJob_TerminalConflictIsToolError checks that kretto's refusal of a job
// control call reaches the agent as a tool error: suspending a job in a terminal state answers
// 409 and the text carries both the status and the reason text.
func TestServer_CallSuspendJob_TerminalConflictIsToolError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"Conflict","message":"job \"task-1\" is in terminal state","code":409}`))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolSuspendJob,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error (IsError), got: %v", res.Content)
	}

	got := textOf(res)
	if !strings.Contains(got, "409") {
		t.Errorf("error text does not contain HTTP status 409: %q", got)
	}
	if !strings.Contains(got, "terminal state") {
		t.Errorf("error text does not contain the reason text: %q", got)
	}
}

// TestServer_CallRunCronJob_ReturnsReceipt checks the manual cron run flow: the tool POSTs to
// /api/v1/cronjobs/{name}/run and returns the receipt with the run id to poll.
func TestServer_CallRunCronJob_ReturnsReceipt(t *testing.T) {
	var gotMethod, gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(runCronJobResponsePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, "sk-token"))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolRunCronJob,
		Arguments: map[string]any{"name": "report"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want %q", gotMethod, http.MethodPost)
	}
	if gotPath != "/api/v1/cronjobs/report/run" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/cronjobs/report/run")
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded["id"] != "report-manual-1766000000" || decoded["cronjob"] != "report" {
		t.Errorf("decoded content = %v, want id=report-manual-1766000000 cronjob=report", decoded)
	}
	if res.StructuredContent == nil {
		t.Error("structured content is empty")
	}
}

// TestServer_CallRunCronJob_EmptyNameRejected checks input validation: an empty CronJob name is
// rejected by the tool itself and no HTTP request is sent to kretto.
func TestServer_CallRunCronJob_EmptyNameRejected(t *testing.T) {
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(runCronJobResponsePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolRunCronJob,
		Arguments: map[string]any{"name": ""},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Errorf("expected an error: an empty name must not pass validation")
	}
	if called {
		t.Error("no request to kretto must be made for invalid input")
	}
}

// TestServer_CallListActions_EncodesQueryAndDecodesPage checks the list actions flow: the agent
// arguments become the query string of GET /api/v1/actions (a false enabled filter is sent, not
// omitted; the name filter is passed through), no filters produce an empty query, the summary
// view stays the kretto default (view=full is never requested: the domain spec carries environment
// values and webhook settings and must not reach the model), and the decoded ActionSummaryPage
// comes back as structured content.
func TestServer_CallListActions_EncodesQueryAndDecodesPage(t *testing.T) {
	cases := []struct {
		name      string
		arguments map[string]any
		wantQuery string
	}{
		{
			name:      "enabled=false and page are sent",
			arguments: map[string]any{"enabled": false, "page": 2},
			wantQuery: "enabled=false&page=2",
		},
		{
			name:      "name, enabled and page are sent",
			arguments: map[string]any{"name": "report", "enabled": true, "page": 2},
			wantQuery: "name=report&enabled=true&page=2",
		},
		{
			name:      "no filters is an empty query",
			arguments: nil,
			wantQuery: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotQuery string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(actionSummaryPagePayload))
			}))
			defer ts.Close()

			session := connect(t, newTestServer(t, ts.URL, ""))
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      toolListActions,
				Arguments: tc.arguments,
			})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError {
				t.Fatalf("tool returned an error: %v", res.Content)
			}

			if gotPath != "/api/v1/actions" {
				t.Errorf("request path = %q, want %q", gotPath, "/api/v1/actions")
			}
			if gotQuery != tc.wantQuery {
				t.Errorf("query = %q, want %q", gotQuery, tc.wantQuery)
			}

			var decoded struct {
				Items []map[string]any `json:"items"`
				Total int              `json:"total"`
			}
			if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
				t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
			}
			if decoded.Total != 3 {
				t.Errorf("decoded total = %d, want 3", decoded.Total)
			}
			if len(decoded.Items) != 1 {
				t.Fatalf("decoded items = %v, want one summary", decoded.Items)
			}
			if decoded.Items[0]["name"] != "report" || decoded.Items[0]["manual_run"] != true {
				t.Errorf("decoded summary = %v, want name=report manual_run=true", decoded.Items[0])
			}
			if _, ok := decoded.Items[0]["payload_fields"]; !ok {
				t.Errorf("decoded summary has no payload_fields: %v", decoded.Items[0])
			}
			if res.StructuredContent == nil {
				t.Error("structured content is empty")
			}
		})
	}
}

// TestServer_CallGetAction_ReturnsActionWithSpec checks the get action flow: the tool looks the
// Action up through the exact name filter of the list with view=full (the specification has no
// external get-by-name endpoint), and the Action with its domain spec comes back to the agent as
// structured content.
func TestServer_CallGetAction_ReturnsActionWithSpec(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(actionWithSpecPayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetAction,
		Arguments: map[string]any{"name": "report"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	if gotPath != "/api/v1/actions" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/actions")
	}
	if gotQuery != "name=report&view=full" {
		t.Errorf("query = %q, want %q", gotQuery, "name=report&view=full")
	}

	var decoded struct {
		Name string         `json:"name"`
		Spec map[string]any `json:"spec"`
	}
	if err := json.Unmarshal([]byte(textOf(res)), &decoded); err != nil {
		t.Fatalf("tool content is not valid JSON: %v (%s)", err, textOf(res))
	}
	if decoded.Name != "report" {
		t.Errorf("decoded name = %q, want %q", decoded.Name, "report")
	}
	if decoded.Spec == nil {
		t.Errorf("decoded Action has no domain spec: %s", textOf(res))
	}
	if res.StructuredContent == nil {
		t.Error("structured content is empty")
	}
}

// TestServer_CallGetAction_EmptyNameRejected checks that an empty Action name is rejected before
// any HTTP request is sent: the exact name filter would otherwise list every Action instead of
// one.
func TestServer_CallGetAction_EmptyNameRejected(t *testing.T) {
	requests := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(actionWithSpecPayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetAction,
		Arguments: map[string]any{"name": "  "},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error (IsError), got: %v", res.Content)
	}
	if requests != 0 {
		t.Errorf("requests = %d, want 0: the empty name must be rejected before the HTTP call", requests)
	}
}

// TestServer_CallGetAction_NotFoundIsToolError checks that an unknown Action name answers a tool
// error: the exact name filter returns an empty page and the tool turns it into "not found"
// instead of echoing an empty Action.
func TestServer_CallGetAction_NotFoundIsToolError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items": [], "page": 1, "page_size": 20, "total": 0}`))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetAction,
		Arguments: map[string]any{"name": "missing"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error (IsError), got: %v", res.Content)
	}
	if !strings.Contains(textOf(res), "not found") {
		t.Errorf("tool error = %q, want it to mention not found", textOf(res))
	}
}

// TestServer_ToolAnnotations checks the MCP tool annotations clients use for permission prompts:
// every tool is titled and closed-world, read tools are read-only, and write tools carry the
// destructive/idempotent hints that match the kretto contract (create/delete/suspend/resume are
// idempotent by task id, run_cronjob starts a new run on every call).
func TestServer_ToolAnnotations(t *testing.T) {
	session := connect(t, newTestServer(t, "http://127.0.0.1:1", ""))

	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	cases := []struct {
		name        string
		readOnly    bool
		destructive bool
		idempotent  bool
	}{
		{name: toolGetExecution, readOnly: true},
		{name: toolListJobs, readOnly: true},
		{name: toolGetJob, readOnly: true},
		{name: toolListCronJobs, readOnly: true},
		{name: toolListActions, readOnly: true},
		{name: toolGetAction, readOnly: true},
		{name: toolCreateJob, idempotent: true},
		{name: toolDeleteJob, destructive: true, idempotent: true},
		{name: toolSuspendJob, idempotent: true},
		{name: toolResumeJob, idempotent: true},
		{name: toolRunCronJob},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := findTool(res.Tools, tc.name)
			if tool == nil {
				t.Fatalf("tool %s is not registered", tc.name)
			}

			ann := tool.Annotations
			if ann == nil {
				t.Fatalf("tool %s has no annotations", tc.name)
			}
			if strings.TrimSpace(ann.Title) == "" {
				t.Error("title is empty")
			}
			if ann.ReadOnlyHint != tc.readOnly {
				t.Errorf("ReadOnlyHint = %v, want %v", ann.ReadOnlyHint, tc.readOnly)
			}
			if ann.OpenWorldHint == nil || *ann.OpenWorldHint {
				t.Errorf("OpenWorldHint = %v, want false", ann.OpenWorldHint)
			}
			if ann.IdempotentHint != tc.idempotent {
				t.Errorf("IdempotentHint = %v, want %v", ann.IdempotentHint, tc.idempotent)
			}

			// DestructiveHint is meaningful only for a write tool; there it must be set explicitly
			if !tc.readOnly {
				if ann.DestructiveHint == nil {
					t.Fatal("DestructiveHint is not set")
				}
				if *ann.DestructiveHint != tc.destructive {
					t.Errorf("DestructiveHint = %v, want %v", *ann.DestructiveHint, tc.destructive)
				}
			}
		})
	}
}

// TestServer_ToolContours checks the tool exposure filter: only the enabled contours are
// registered, write tools appear only for contours opened for writing, and a write flag for a
// contour that is not enabled registers nothing.
func TestServer_ToolContours(t *testing.T) {
	cases := []struct {
		name  string
		tools conf.ToolsConfiguration
		want  []string
	}{
		{
			name:  "default exposure is every contour read-only",
			tools: conf.ToolsConfiguration{Contours: conf.AllContours()},
			want:  []string{toolGetExecution, toolListJobs, toolGetJob, toolListCronJobs, toolListActions, toolGetAction},
		},
		{
			name:  "jobs contour without write",
			tools: conf.ToolsConfiguration{Contours: []string{conf.ContourJobs}},
			want:  []string{toolListJobs, toolGetJob},
		},
		{
			name: "jobs contour with write",
			tools: conf.ToolsConfiguration{
				Contours: []string{conf.ContourJobs},
				Write:    []string{conf.ContourJobs},
			},
			want: []string{
				toolListJobs, toolGetJob,
				toolCreateJob, toolDeleteJob, toolSuspendJob, toolResumeJob,
			},
		},
		{
			name: "cronjobs contour with write",
			tools: conf.ToolsConfiguration{
				Contours: []string{conf.ContourCronJobs},
				Write:    []string{conf.ContourCronJobs},
			},
			want: []string{toolListCronJobs, toolRunCronJob},
		},
		{
			name: "write flag for a disabled contour registers nothing extra",
			tools: conf.ToolsConfiguration{
				Contours: []string{conf.ContourActions},
				Write:    []string{conf.ContourJobs},
			},
			want: []string{toolListActions, toolGetAction},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := connect(t, newTestServerWithTools(t, "http://127.0.0.1:1", "", tc.tools))

			res, err := session.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}

			got := make([]string, 0, len(res.Tools))
			for _, tl := range res.Tools {
				got = append(got, tl.Name)
			}
			slices.Sort(got)

			want := slices.Clone(tc.want)
			slices.Sort(want)

			if !slices.Equal(got, want) {
				t.Errorf("registered tools = %v, want %v", got, want)
			}
		})
	}
}

// TestServer_CallGetExecution_ServerErrorMasked checks SR-6: a 500 answer of kretto reaches the
// agent as a tool error with the HTTP status only — its message and body carry internal k8s
// details — while the raw body is written to the server log for diagnostics.
func TestServer_CallGetExecution_ServerErrorMasked(t *testing.T) {
	const internal = "k8s boom: pod kretto-0 details"

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"Internal Server Error","message":"` + internal + `","code":500}`))
	}))
	defer ts.Close()

	client, err := kretto.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("kretto.NewClient: %v", err)
	}

	var buf bytes.Buffer
	logger := log.New(log.Options{Level: "info", Encoding: "json", Writer: &buf})
	session := connect(t, newServer(client, logger, fullToolExposure()))

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": "task-1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error (IsError), got: %v", res.Content)
	}

	got := textOf(res)
	if !strings.Contains(got, "500") {
		t.Errorf("error text does not contain HTTP status 500: %q", got)
	}
	if strings.Contains(got, internal) {
		t.Errorf("error text leaks the internal kretto error: %q", got)
	}

	logged := buf.String()
	if !strings.Contains(logged, internal) {
		t.Errorf("server log lost the kretto body: %s", logged)
	}
	if !strings.Contains(logged, `"kretto_body"`) {
		t.Errorf("server log has no kretto_body field: %s", logged)
	}
}

// recordingTracer installs a recording TracerProvider and the W3C propagator as the global ones and
// restores the previous globals when the test ends, so a test cannot leak a provider into the next
// one; the recording provider turns the noop spans of the server into real ones
func recordingTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	prevProvider := otel.GetTracerProvider()
	prevPropagator := otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	t.Cleanup(func() {
		otel.SetTracerProvider(prevProvider)
		otel.SetTextMapPropagator(prevPropagator)
		_ = provider.Shutdown(context.Background())
	})

	return recorder
}

// TestServer_CallCreateJob_PropagatesTrace checks the trace of a create-job call end to end: the
// tool call span becomes the parent of the kretto HTTP request (the traceparent header carries its
// trace id) and the same trace goes into the task trace_context, so kretto continues the trace in
// the job pods. The existing create-job tests run with tracing off and see no trace_context.
func TestServer_CallCreateJob_PropagatesTrace(t *testing.T) {
	recorder := recordingTracer(t)

	var gotTraceParent string
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceParent = r.Header.Get("Traceparent")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decoding the create job request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(createJobResponsePayload))
	}))
	defer ts.Close()

	session := connect(t, newTestServer(t, ts.URL, ""))
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolCreateJob,
		Arguments: map[string]any{"id": "task-1", "type": "report"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %v", res.Content)
	}

	var toolTraceID trace.TraceID
	var endedNames []string
	for _, span := range recorder.Ended() {
		endedNames = append(endedNames, span.Name())
		if span.Name() == "tool "+toolCreateJob {
			toolTraceID = span.SpanContext().TraceID()
		}
	}
	if !toolTraceID.IsValid() {
		t.Fatalf("no ended span %q, ended spans: %v", "tool "+toolCreateJob, endedNames)
	}

	if !strings.HasPrefix(gotTraceParent, "00-"+toolTraceID.String()+"-") {
		t.Errorf("kretto request Traceparent = %q, want the trace of the tool span %s", gotTraceParent, toolTraceID)
	}

	traceContext, _ := gotBody["trace_context"].(map[string]any)
	gotTaskTraceParent, _ := traceContext["traceparent"].(string)
	if !strings.HasPrefix(gotTaskTraceParent, "00-"+toolTraceID.String()+"-") {
		t.Errorf("task trace_context.traceparent = %q, want the trace of the tool span %s", gotTaskTraceParent, toolTraceID)
	}
}

// TestServer_ReportsVersion checks that the MCP initialization result advertises the build
// version of the server: an agent or operator can tell which binary answers (version.Release is
// injected via -ldflags, "unset" for a plain go build).
func TestServer_ReportsVersion(t *testing.T) {
	session := connect(t, newTestServer(t, "http://kretto.invalid", ""))

	res := session.InitializeResult()
	if res == nil || res.ServerInfo == nil {
		t.Fatalf("InitializeResult has no ServerInfo: %+v", res)
	}
	if res.ServerInfo.Name != "kretto-mcp" {
		t.Errorf("ServerInfo.Name = %q, want kretto-mcp", res.ServerInfo.Name)
	}
	if res.ServerInfo.Version != version.Release {
		t.Errorf("ServerInfo.Version = %q, want version.Release %q", res.ServerInfo.Version, version.Release)
	}
}

// TestServer_CallGetExecution_ToolMetrics checks the tool call metrics wiring: a successful call
// is counted as result=ok, a refused call (empty id, rejected before any HTTP request) as
// result=error, and both are visible in the instance scrape
func TestServer_CallGetExecution_ToolMetrics(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	defer ts.Close()

	client, err := kretto.NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("kretto.NewClient: %v", err)
	}

	m := metrics.New(metrics.Options{Version: "test"})
	session := connect(t, newServerWithMetrics(client, log.Nop(), fullToolExposure(), m))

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

	res, err = session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolGetExecution,
		Arguments: map[string]any{"id": ""},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected a tool error for the empty id, got: %v", res.Content)
	}

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	if !strings.Contains(body, `kretto_mcp_tool_calls_total{result="ok",tool="kretto_get_execution"} 1`) {
		t.Errorf("scrape has no ok tool call counter: %s", body)
	}
	if !strings.Contains(body, `kretto_mcp_tool_calls_total{result="error",tool="kretto_get_execution"} 1`) {
		t.Errorf("scrape has no error tool call counter: %s", body)
	}
}

// TestStartMetricsServer_ServesAndStops checks the metrics endpoint lifecycle: an empty address
// turns the endpoint off, a bound one serves the registry over HTTP and the stop function shuts
// the listener down
func TestStartMetricsServer_ServesAndStops(t *testing.T) {
	addr, stop, err := startMetricsServer("", metrics.New(metrics.Options{}).Handler(), log.Nop())
	if err != nil || addr != "" {
		t.Fatalf("startMetricsServer(empty) = (%q, %v), want (\"\", nil)", addr, err)
	}
	stop()

	m := metrics.New(metrics.Options{Version: "v9.9.9", Commit: "abc"})

	addr, stop, err = startMetricsServer("127.0.0.1:0", m.Handler(), log.Nop())
	if err != nil {
		t.Fatalf("startMetricsServer: %v", err)
	}
	if addr == "" {
		t.Fatalf("startMetricsServer returned an empty address")
	}

	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read metrics body: %v", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), `kretto_mcp_build_info{commit="abc",version="v9.9.9"} 1`) {
		t.Errorf("metrics body has no build_info: %s", body)
	}

	stop()

	if resp, err := http.Get("http://" + addr + "/metrics"); err == nil {
		resp.Body.Close()
		t.Errorf("the metrics endpoint still answers after stop")
	}
}

func textOf(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
