package kretto

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"kretto-mcp/internal/kretto/oapi"
)

// executionPayload is a minimal ExecutionResultResponse: every field the specification marks as
// required is present, timestamps are RFC 3339.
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

// TestClient_GetExecution_OK checks the generated client wiring on the happy path: GET
// /api/v1/executions/{id} with the Bearer token and the Accept header, a trailing slash in the
// base URL is tolerated and the response is decoded into the specification's model.
func TestClient_GetExecution_OK(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotAccept string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	defer ts.Close()

	c, err := NewClient(ts.URL+"/", "sk-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	res, err := c.GetExecution(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}

	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want %q", gotMethod, http.MethodGet)
	}
	if gotPath != "/api/v1/executions/task-1" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/executions/task-1")
	}
	if gotAuth != "Bearer sk-token" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer sk-token")
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q, want %q", gotAccept, "application/json")
	}

	if res.Id != "task-1" || res.Status != "Succeeded" || res.ActionName != "report" {
		t.Errorf("decoded result = %+v, want id=task-1 status=Succeeded actionName=report", res)
	}
	if res.Duration != "1m30s" || res.DeliveryState != "Delivered" {
		t.Errorf("decoded result = %+v, want duration=1m30s deliveryState=Delivered", res)
	}
	if want := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC); !res.StartTime.Equal(want) {
		t.Errorf("StartTime = %s, want %s", res.StartTime, want)
	}
}

// TestClient_GetExecution_NoToken checks that an empty token means "no Authorization header":
// kretto without auth must not receive a stray empty Bearer header.
func TestClient_GetExecution_NoToken(t *testing.T) {
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	defer ts.Close()

	c, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := c.GetExecution(context.Background(), "task-1"); err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization = %q, want the header to be absent", gotAuth)
	}
}

// TestClient_GetExecution_Non2xx_ReturnsAPIError checks the error contract for non-2xx answers:
// the caller gets *APIError with the HTTP status and raw body, and the ErrorResponse fields
// (reason, message) are decoded when the body has that shape.
func TestClient_GetExecution_Non2xx_ReturnsAPIError(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantReason  string
		wantMessage string
	}{
		{
			name:        "not found",
			status:      http.StatusNotFound,
			body:        `{"error":"Not Found","message":"Execution not found","code":404}`,
			wantMessage: "Execution not found",
		},
		{
			name:        "rejection with a machine-readable reason",
			status:      http.StatusConflict,
			body:        `{"error":"Conflict","message":"id is already used by another action","code":409,"reason":"id_reused"}`,
			wantReason:  "id_reused",
			wantMessage: "id is already used by another action",
		},
		{
			name:   "internal error with a non-JSON body",
			status: http.StatusInternalServerError,
			body:   `boom`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()

			c, err := NewClient(ts.URL, "")
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}

			_, err = c.GetExecution(context.Background(), "task-1")
			if err == nil {
				t.Fatalf("expected an error on HTTP %d, got nil", tc.status)
			}

			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("expected *APIError, got %T: %v", err, err)
			}
			if apiErr.Status != tc.status {
				t.Errorf("Status = %d, want %d", apiErr.Status, tc.status)
			}
			if apiErr.Body != tc.body {
				t.Errorf("Body = %q, want %q", apiErr.Body, tc.body)
			}
			if apiErr.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", apiErr.Reason, tc.wantReason)
			}
			if apiErr.Message != tc.wantMessage {
				t.Errorf("Message = %q, want %q", apiErr.Message, tc.wantMessage)
			}
		})
	}
}

// TestClient_GetExecution_UnexpectedBodyOn200 checks that a 200 answer whose body does not fit the
// contract is reported as a decode error instead of being misreported as an HTTP failure.
func TestClient_GetExecution_UnexpectedBodyOn200(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`not-json`))
	}))
	defer ts.Close()

	c, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	_, err = c.GetExecution(context.Background(), "task-1")
	if err == nil {
		t.Fatal("expected an error on an undecodable 200 body, got nil")
	}
	if strings.Contains(err.Error(), "kretto API: HTTP") {
		t.Errorf("error must not be reported as an HTTP failure: %v", err)
	}
}

// TestClient_ListJobs_EncodesQueryAndDecodesPage checks the listJobs wiring: the filters and the
// paging go to the query string and the answer is decoded into JobPage.
func TestClient_ListJobs_EncodesQueryAndDecodesPage(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"items": [
				{"action": "report", "duration": 90, "id": "task-1", "name": "task-1",
				 "parallelism": 1, "state": "Succeeded", "state_kube": "Succeeded",
				 "suspend": false, "terminal": true}
			],
			"page": 2,
			"page_size": 5,
			"total": 11
		}`))
	}))
	defer ts.Close()

	c, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	action := "report"
	page := 2
	pageSize := 5

	res, err := c.ListJobs(context.Background(), oapi.ListJobsParams{
		Action:   &action,
		Page:     &page,
		PageSize: &pageSize,
	})
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}

	if gotPath != "/api/v1/jobs" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/jobs")
	}
	if want := "action=report&page=2&page_size=5"; gotQuery != want {
		t.Errorf("query = %q, want %q", gotQuery, want)
	}
	if res.Total != 11 || res.Page != 2 || res.PageSize != 5 {
		t.Errorf("decoded page = %+v, want total=11 page=2 page_size=5", res)
	}
	if len(res.Items) != 1 || res.Items[0].Action != "report" || res.Items[0].Name != "task-1" {
		t.Errorf("decoded items = %+v, want one job action=report name=task-1", res.Items)
	}
}

// TestClient_ListJobs_EmptyParamsNoQuery checks that nil filters produce no query string at all:
// the agent's "list everything" call must not send empty parameters.
func TestClient_ListJobs_EmptyParamsNoQuery(t *testing.T) {
	var gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items": [], "page": 1, "page_size": 20, "total": 0}`))
	}))
	defer ts.Close()

	c, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := c.ListJobs(context.Background(), oapi.ListJobsParams{}); err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	if gotQuery != "" {
		t.Errorf("query = %q, want an empty query string", gotQuery)
	}
}

// TestClientWithToken_OverridesConfiguredToken checks the per-request token contract used by the
// HTTP token forwarding: a token in the context replaces the configured one for that call only,
// and an empty context token keeps the configured token, so stdio clients are unaffected.
func TestClientWithToken_OverridesConfiguredToken(t *testing.T) {
	cases := []struct {
		name           string
		configured     string
		ctxToken       string
		wantAuthHeader string
	}{
		{
			name:           "configured token by default",
			configured:     "sk-configured",
			wantAuthHeader: "Bearer sk-configured",
		},
		{
			name:           "context token overrides the configured token",
			configured:     "sk-configured",
			ctxToken:       "sk-request",
			wantAuthHeader: "Bearer sk-request",
		},
		{
			name:           "empty context token keeps the configured token",
			configured:     "sk-configured",
			ctxToken:       "",
			wantAuthHeader: "Bearer sk-configured",
		},
		{
			name:           "context token without a configured token",
			configured:     "",
			ctxToken:       "sk-request",
			wantAuthHeader: "Bearer sk-request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(executionPayload))
			}))
			defer ts.Close()

			c, err := NewClient(ts.URL, tc.configured)
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}

			if _, err := c.GetExecution(WithToken(context.Background(), tc.ctxToken), "task-1"); err != nil {
				t.Fatalf("GetExecution: %v", err)
			}

			if gotAuth != tc.wantAuthHeader {
				t.Errorf("Authorization = %q, want %q", gotAuth, tc.wantAuthHeader)
			}
		})
	}
}

// TestClient_AuthStatus_ReturnsCallerIdentity checks the identity lookup used by the HTTP tool
// profiles: GET /api/v1/auth/status goes out with the bearer token from the context, and the
// decoded identity carries the method and the API client name the profile routing relies on.
func TestClient_AuthStatus_ReturnsCallerIdentity(t *testing.T) {
	var gotPath, gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"enabled":true,"authenticated":true,"method":"bearer","username":"mcp-rw"}`))
	}))
	defer ts.Close()

	c, err := NewClient(ts.URL, "sk-configured")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	status, err := c.AuthStatus(WithToken(context.Background(), "sk-request"))
	if err != nil {
		t.Fatalf("AuthStatus: %v", err)
	}

	if gotPath != "/api/v1/auth/status" {
		t.Errorf("request path = %q, want %q", gotPath, "/api/v1/auth/status")
	}
	if gotAuth != "Bearer sk-request" {
		t.Errorf("Authorization = %q, want the request token %q", gotAuth, "Bearer sk-request")
	}
	if !status.Enabled || !status.Authenticated {
		t.Errorf("status = %+v, want enabled and authenticated", status)
	}
	if status.Username == nil || *status.Username != "mcp-rw" {
		t.Errorf("Username = %v, want the API client name mcp-rw", status.Username)
	}
}

// recordingObserver records the requests reported by the client
type recordingObserver struct {
	requests []observedRequest
}

// observedRequest is one request reported to the recording observer
type observedRequest struct {
	method   string
	path     string
	status   int
	duration time.Duration
}

// ObserveKrettoRequest records the request
func (o *recordingObserver) ObserveKrettoRequest(method, path string, status int, duration time.Duration) {
	o.requests = append(o.requests, observedRequest{method: method, path: path, status: status, duration: duration})
}

// TestClient_ObservesRequests checks the observer contract of the client: every outgoing request
// is reported with its method, raw path, status code and a positive duration, and a transport
// failure is reported with status 0; the observer is optional (a nil one is a no-op)
func TestClient_ObservesRequests(t *testing.T) {
	observer := &recordingObserver{}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	defer ts.Close()

	client, err := NewClient(ts.URL, "", WithObserver(observer))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := client.GetExecution(context.Background(), "task-1"); err != nil {
		t.Fatalf("GetExecution: %v", err)
	}

	if len(observer.requests) != 1 {
		t.Fatalf("observed %d requests, want 1", len(observer.requests))
	}
	got := observer.requests[0]
	if got.method != http.MethodGet || got.path != "/api/v1/executions/task-1" || got.status != http.StatusOK || got.duration <= 0 {
		t.Errorf("observed request = %+v, want GET /api/v1/executions/task-1 with status 200 and a positive duration", got)
	}

	failing, err := NewClient("http://127.0.0.1:1", "", WithObserver(observer))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	if _, err := failing.GetExecution(context.Background(), "task-2"); err == nil {
		t.Fatalf("GetExecution to a closed port: expected an error, got nil")
	}
	if len(observer.requests) != 2 {
		t.Fatalf("observed %d requests after the failure, want 2", len(observer.requests))
	}
	if got := observer.requests[1]; got.status != 0 || got.path != "/api/v1/executions/task-2" {
		t.Errorf("failed request = %+v, want status 0 and the raw path", got)
	}
}

// TestClient_CarriesTraceParent checks the trace propagation contract of the client: every kretto
// request is wrapped in a client span (GET, kind client) whose parent is the calling span, and the
// request carries the W3C traceparent of the client span — so the kretto server span becomes the
// child of the client span, not a sibling of the tool span; without a calling span the client span
// starts a new trace and the header still carries it.
func TestClient_CarriesTraceParent(t *testing.T) {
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

	var gotTraceParent string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceParent = r.Header.Get("Traceparent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(executionPayload))
	}))
	defer ts.Close()

	client, err := NewClient(ts.URL, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	ctx, span := otel.Tracer("test").Start(context.Background(), "tool kretto_get_execution")
	callSpan := span.SpanContext()

	if _, err := client.GetExecution(ctx, "task-1"); err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	span.End()

	if !strings.HasPrefix(gotTraceParent, "00-"+callSpan.TraceID().String()+"-") {
		t.Errorf("Traceparent = %q, want the trace of the call span %s", gotTraceParent, callSpan.TraceID())
	}

	clientSpanFound := false
	for _, recorderSpan := range recorder.Ended() {
		if recorderSpan.SpanKind() != trace.SpanKindClient {
			continue
		}
		clientSpanFound = true
		if recorderSpan.Name() != http.MethodGet {
			t.Errorf("client span name = %q, want %s", recorderSpan.Name(), http.MethodGet)
		}
		if recorderSpan.Parent().SpanID() != callSpan.SpanID() {
			t.Errorf("client span parent span id = %s, want the call span %s", recorderSpan.Parent().SpanID(), callSpan.SpanID())
		}
		if !strings.HasPrefix(gotTraceParent, "00-"+recorderSpan.SpanContext().TraceID().String()+"-"+recorderSpan.SpanContext().SpanID().String()+"-") {
			t.Errorf("Traceparent = %q, want the client span %s/%s", gotTraceParent, recorderSpan.SpanContext().TraceID(), recorderSpan.SpanContext().SpanID())
		}
	}
	if !clientSpanFound {
		t.Errorf("no client span ended, want the transport to wrap the request in one")
	}

	gotTraceParent = ""
	if _, err := client.GetExecution(context.Background(), "task-1"); err != nil {
		t.Fatalf("GetExecution without a calling span: %v", err)
	}
	if !strings.HasPrefix(gotTraceParent, "00-") {
		t.Errorf("Traceparent without a calling span = %q, want a new trace of the client span", gotTraceParent)
	}
}

// TestAPIError_ErrorMessage checks the text the agent sees for a non-2xx kretto answer: a client
// error keeps the machine-readable reason and the human-readable message of the specification
// (never the raw body), while a server error answers with its status only because its body and
// message carry the internal kretto error (k8s details).
func TestAPIError_ErrorMessage(t *testing.T) {
	const rawBody = `{"error":"x","message":"y","detail":"RAW-BODY-MARKER"}`

	cases := []struct {
		name         string
		apiErr       APIError
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:         "reason and message",
			apiErr:       APIError{Status: http.StatusConflict, Reason: "id_reused", Message: "id is already used by another action", Body: rawBody},
			wantContains: []string{"HTTP 409", "(id_reused)", "id is already used by another action"},
			wantAbsent:   []string{"RAW-BODY-MARKER"},
		},
		{
			name:         "reason only",
			apiErr:       APIError{Status: http.StatusConflict, Reason: "id_reused", Body: rawBody},
			wantContains: []string{"HTTP 409", "(id_reused)"},
			wantAbsent:   []string{"RAW-BODY-MARKER"},
		},
		{
			name:         "message only",
			apiErr:       APIError{Status: http.StatusNotFound, Message: "Execution not found", Body: rawBody},
			wantContains: []string{"HTTP 404", "Execution not found"},
			wantAbsent:   []string{"RAW-BODY-MARKER"},
		},
		{
			name:         "no reason and no message",
			apiErr:       APIError{Status: http.StatusBadRequest, Body: rawBody},
			wantContains: []string{"HTTP 400"},
			wantAbsent:   []string{"RAW-BODY-MARKER", "HTTP 400:"},
		},
		{
			name:         "server error hides the internal message and body",
			apiErr:       APIError{Status: http.StatusInternalServerError, Message: "k8s boom", Body: "RAW-BODY-MARKER"},
			wantContains: []string{"HTTP 500"},
			wantAbsent:   []string{"k8s boom", "RAW-BODY-MARKER"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.apiErr.Error()

			for _, want := range tc.wantContains {
				if !strings.Contains(got, want) {
					t.Errorf("Error() = %q, want it to contain %q", got, want)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(got, absent) {
					t.Errorf("Error() = %q, want it not to contain %q", got, absent)
				}
			}
		})
	}
}
