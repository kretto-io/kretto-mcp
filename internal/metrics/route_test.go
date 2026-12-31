package metrics

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMetrics_ObserveKrettoRequest checks the outgoing request contract: the raw path is mapped to
// the specification route template, the status code becomes the code label (0 when there was no
// response) and the duration is observed under the route template
func TestMetrics_ObserveKrettoRequest(t *testing.T) {
	m := New(Options{})

	m.ObserveKrettoRequest(http.MethodPost, "/api/v1/jobs/task-1/suspend", http.StatusOK, 5*time.Millisecond)
	m.ObserveKrettoRequest(http.MethodPost, "/api/v1/jobs/task-2/suspend", 0, 2*time.Millisecond)

	body := scrape(t, m)
	if !strings.Contains(body, `kretto_mcp_kretto_requests_total{code="200",method="POST",route="/api/v1/jobs/{id}/suspend"} 1`) {
		t.Errorf("scrape has no request counter for the route template: %s", body)
	}
	if !strings.Contains(body, `kretto_mcp_kretto_requests_total{code="0",method="POST",route="/api/v1/jobs/{id}/suspend"} 1`) {
		t.Errorf("scrape has no request counter for the failed call: %s", body)
	}
	if !strings.Contains(body, `kretto_mcp_kretto_requests_duration_seconds_count{method="POST",route="/api/v1/jobs/{id}/suspend"} 2`) {
		t.Errorf("scrape has no duration observations: %s", body)
	}
}

// TestRouteTemplate checks that the route label is the specification path template: raw paths with
// task ids collapse into one closed-set value, unknown paths become unmatched
func TestRouteTemplate(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{path: "/api/v1/jobs", want: "/api/v1/jobs"},
		{path: "/api/v1/jobs/task-1", want: "/api/v1/jobs/{id}"},
		{path: "/api/v1/jobs/task-1/suspend", want: "/api/v1/jobs/{id}/suspend"},
		{path: "/api/v1/jobs/task-1/resume", want: "/api/v1/jobs/{id}/resume"},
		{path: "/api/v1/executions/task-1", want: "/api/v1/executions/{id}"},
		{path: "/api/v1/cronjobs", want: "/api/v1/cronjobs"},
		{path: "/api/v1/cronjobs/report/run", want: "/api/v1/cronjobs/{name}/run"},
		{path: "/api/v1/actions", want: "/api/v1/actions"},
		{path: "/api/v1/actions/report", want: "/api/v1/actions/{name}"},
		{path: "/api/v1/action-executions", want: "/api/v1/action-executions"},
		{path: "/api/v1/action-executions/exec-1", want: "/api/v1/action-executions/{id}"},
		{path: "/api/v1/action-executions/exec-1/delivery/replay", want: "/api/v1/action-executions/{id}/delivery/replay"},
		{path: "/api/v1/auth/status", want: "/api/v1/auth/status"},
		{path: "/api/v1/auth/login", want: "/api/v1/auth/login"},
		{path: "/api/v1/auth/logout", want: "/api/v1/auth/logout"},
		{path: "/api/v1/queue/length", want: "/api/v1/queue/length"},
		{path: "/api/v1/queue/jobs/messages", want: "/api/v1/queue/{queueType}/messages"},
		{path: "/api/v1/queue/jobs/messages/msg-1", want: "/api/v1/queue/{queueType}/messages/{id}"},
		{path: "/api/v1/queue/jobs/requeue", want: "/api/v1/queue/{queueType}/requeue"},
		{path: "/api/v1/jobs/task-1/unknown", want: "unmatched"},
		{path: "/other", want: "unmatched"},
	}

	for _, tc := range cases {
		if got := routeTemplate(tc.path); got != tc.want {
			t.Errorf("routeTemplate(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// TestRouteTemplate_CoversSpec guards the closed set of the route label against the vendored
// OpenAPI specification: every path of the API gets a template, never "unmatched", so a new
// endpoint cannot slip into the metrics under an unknown route
func TestRouteTemplate_CoversSpec(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read the vendored specification: %v", err)
	}

	paths := specPaths(string(spec))
	if len(paths) == 0 {
		t.Fatalf("the specification lists no paths")
	}

	for _, path := range paths {
		if got := routeTemplate(path); got == "unmatched" {
			t.Errorf("routeTemplate(%q) = unmatched, want the route template of the specification path", path)
		}
	}
}

// specPaths extracts the path keys of the paths section of the specification
func specPaths(spec string) []string {
	var paths []string

	inPaths := false

	for _, line := range strings.Split(spec, "\n") {
		if line == "paths:" {
			inPaths = true

			continue
		}

		if !inPaths {
			continue
		}

		if line != "" && !strings.HasPrefix(line, " ") {
			break
		}

		if !strings.HasPrefix(line, "  /") {
			continue
		}

		if path, _, found := strings.Cut(strings.TrimPrefix(line, "  "), ":"); found {
			paths = append(paths, path)
		}
	}

	return paths
}

// TestMetrics_NilIsNoop checks the nil contract: a nil *Metrics is a no-op for the observers and
// serves nothing (404), so the callers never check whether the metrics are collected
func TestMetrics_NilIsNoop(t *testing.T) {
	var m *Metrics

	m.ObserveToolCall("kretto_get_job", "ok", time.Millisecond)
	m.ObserveKrettoRequest(http.MethodGet, "/api/v1/jobs", http.StatusOK, time.Millisecond)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("nil metrics handler status = %d, want 404", rec.Code)
	}
}
