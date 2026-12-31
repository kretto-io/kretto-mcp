package metrics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
)

// scrape gathers the registry of the instance through the Handler: the tests check the same path
// a Prometheus scrape takes, so a broken handler wiring (an empty /metrics) fails them
func scrape(t *testing.T, m *Metrics) string {
	t.Helper()

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, want 200", rec.Code)
	}

	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatalf("read scrape body: %v", err)
	}

	return string(body)
}

// TestMetrics_HandlerServesRegistry checks the scrape contract: the handler serves the registry of
// its own instance with the build info and the observed tool calls
func TestMetrics_HandlerServesRegistry(t *testing.T) {
	m := New(Options{Version: "v1.2.3", Commit: "abc1234"})

	body := scrape(t, m)
	if !strings.Contains(body, `kretto_mcp_build_info{commit="abc1234",version="v1.2.3"} 1`) {
		t.Errorf("scrape has no build_info: %s", body)
	}

	m.ObserveToolCall("kretto_get_job", "ok", 15*time.Millisecond)

	body = scrape(t, m)
	if !strings.Contains(body, `kretto_mcp_tool_calls_total{result="ok",tool="kretto_get_job"} 1`) {
		t.Errorf("scrape has no tool call counter: %s", body)
	}
	if !strings.Contains(body, `kretto_mcp_tool_duration_seconds_count{tool="kretto_get_job"} 1`) {
		t.Errorf("scrape has no tool duration observation: %s", body)
	}
}

// TestMetrics_ObserveToolCall checks the tool call contract: the counter is split by tool and
// result (ok, error) and the duration is observed in seconds
func TestMetrics_ObserveToolCall(t *testing.T) {
	m := New(Options{})

	m.ObserveToolCall("kretto_create_job", "ok", 2*time.Second)
	m.ObserveToolCall("kretto_create_job", "error", time.Second)

	body := scrape(t, m)
	if !strings.Contains(body, `kretto_mcp_tool_calls_total{result="ok",tool="kretto_create_job"} 1`) {
		t.Errorf("scrape has no ok counter: %s", body)
	}
	if !strings.Contains(body, `kretto_mcp_tool_calls_total{result="error",tool="kretto_create_job"} 1`) {
		t.Errorf("scrape has no error counter: %s", body)
	}
	if !strings.Contains(body, `kretto_mcp_tool_duration_seconds_sum{tool="kretto_create_job"} 3`) {
		t.Errorf("scrape has no duration sum of 3s: %s", body)
	}
}

// TestMetrics_TotalSuffixIsCounter guards the Prometheus naming convention: every metric whose
// name ends with _total must be a counter, and every histogram is native only (schema set, no
// classic buckets)
func TestMetrics_TotalSuffixIsCounter(t *testing.T) {
	m := New(Options{})
	m.ObserveToolCall("kretto_get_job", "ok", time.Millisecond)
	m.ObserveKrettoRequest(http.MethodGet, "/api/v1/jobs", http.StatusOK, time.Millisecond)

	families, err := m.registry.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	if len(families) == 0 {
		t.Fatalf("registry gathered no families")
	}

	totalFamilies := 0
	histogramFamilies := 0

	for _, family := range families {
		name := family.GetName()
		if strings.HasSuffix(name, "_total") {
			totalFamilies++
			if family.GetType() != dto.MetricType_COUNTER {
				t.Errorf("%s ends with _total but is %v, want a counter", name, family.GetType())
			}
		}

		if family.GetType() != dto.MetricType_HISTOGRAM {
			continue
		}

		histogramFamilies++
		for _, metric := range family.GetMetric() {
			histogram := metric.GetHistogram()
			if len(histogram.GetBucket()) != 0 {
				t.Errorf("%s has classic buckets, want a native histogram only", name)
			}
			if histogram.Schema == nil {
				t.Errorf("%s has no schema, want a native histogram", name)
			}
		}
	}

	if totalFamilies == 0 {
		t.Errorf("no _total family observed, the guard checked nothing")
	}
	if histogramFamilies == 0 {
		t.Errorf("no histogram family observed, the guard checked nothing")
	}
}
