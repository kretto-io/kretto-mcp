package tracing

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"kretto-mcp/log"
)

// withRecordingTracer installs a recording TracerProvider and the W3C propagator as the global ones
// and restores the previous globals when the test ends, so a test cannot leak a provider into the
// next one
func withRecordingTracer(t *testing.T) *tracetest.SpanRecorder {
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

// TestNew_DisabledKeepsNoop checks the default state: without an OTLP endpoint and without the
// stdout protocol New keeps the noop provider, so the helpers produce no spans and the traceparent
// stays empty; Shutdown of a disabled provider must not fail
func TestNew_DisabledKeepsNoop(t *testing.T) {
	prevProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	provider, err := New(context.Background(), log.Nop(), Options{Protocol: protocolHTTP})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := provider.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown: %v", err)
	}

	ctx, span := StartToolSpan(context.Background(), "kretto_get_job")
	defer span.End()

	if trace.SpanContextFromContext(ctx).IsValid() {
		t.Errorf("span context is valid, want the noop provider to produce no spans")
	}
	if got := TraceParent(ctx); got != "" {
		t.Errorf("TraceParent = %q, want empty without tracing", got)
	}
	if got := LogFields(ctx); got != nil {
		t.Errorf("LogFields = %v, want nil without a span", got)
	}
}

// TestNew_InvalidOptions checks that an unknown protocol or sampler is rejected by New instead of
// silently leaving the noop provider: the configuration validation already blocks them, the
// package keeps its own guard for direct callers
func TestNew_InvalidOptions(t *testing.T) {
	prevProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	cases := []struct {
		name    string
		opts    Options
		wantErr string
	}{
		{
			name:    "protocol",
			opts:    Options{Protocol: "grpc", Endpoint: "collector:4318"},
			wantErr: "unsupported OTLP protocol",
		},
		{
			name:    "sampler",
			opts:    Options{Protocol: protocolHTTP, Endpoint: "collector:4318", Sampler: "sometimes"},
			wantErr: "unsupported OTEL_TRACES_SAMPLER",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(context.Background(), log.Nop(), tc.opts); err == nil {
				t.Fatalf("New: expected an error, got nil")
			} else if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("New error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestNew_StdoutEnablesTracing checks that the stdout protocol turns tracing on without any OTLP
// endpoint: the TracerProvider installed by New becomes the global one
func TestNew_StdoutEnablesTracing(t *testing.T) {
	prevProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	provider, err := New(context.Background(), log.Nop(), Options{Protocol: protocolStdout, Sampler: "always_on"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	if _, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider); !ok {
		t.Errorf("global TracerProvider = %T, want the SDK provider installed by New", otel.GetTracerProvider())
	}
}

// TestNew_HTTPExporterSendsSpans checks the OTLP/HTTP wiring: with an endpoint New exports an ended
// span to the collector URL (/v1/traces) and Shutdown flushes the batch, so the spans of a short
// lived process are not lost
func TestNew_HTTPExporterSendsSpans(t *testing.T) {
	requests := make(chan string, 4)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	prevProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	provider, err := New(context.Background(), log.Nop(), Options{
		Protocol: protocolHTTP,
		Endpoint: collector.URL,
		Sampler:  "always_on",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, span := StartToolSpan(context.Background(), "kretto_get_job")
	span.End()

	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case path := <-requests:
		if path != "/v1/traces" {
			t.Errorf("collector path = %q, want /v1/traces", path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the collector received no spans: the OTLP/HTTP exporter is not wired")
	}
}

// TestOTLPTracesURL checks how an OTLP base URL becomes the traces URL: the scheme, host and base
// path are kept and the /v1/traces suffix is appended — WithEndpointURL alone would post to the
// root path of the base URL
func TestOTLPTracesURL(t *testing.T) {
	cases := []struct {
		endpoint string
		want     string
	}{
		{endpoint: "http://collector:4318", want: "http://collector:4318/v1/traces"},
		{endpoint: "https://collector:4318/", want: "https://collector:4318/v1/traces"},
		{endpoint: "http://collector:4318/otlp", want: "http://collector:4318/otlp/v1/traces"},
	}

	for _, tc := range cases {
		got, err := otlpTracesURL(tc.endpoint)
		if err != nil {
			t.Fatalf("otlpTracesURL(%q): %v", tc.endpoint, err)
		}
		if got != tc.want {
			t.Errorf("otlpTracesURL(%q) = %q, want %q", tc.endpoint, got, tc.want)
		}
	}
}

// TestNew_HTTPExporterHostPortEndpoint checks the kretto-style endpoint form: a bare host:port
// (OTEL_EXPORTER_OTLP_ENDPOINT=collector:4318) goes through WithEndpoint, so the exporter appends
// the /v1/traces path itself; the URL form is covered by TestNew_HTTPExporterSendsSpans
func TestNew_HTTPExporterHostPortEndpoint(t *testing.T) {
	requests := make(chan string, 4)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	prevProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	provider, err := New(context.Background(), log.Nop(), Options{
		Protocol: protocolHTTP,
		Endpoint: strings.TrimPrefix(collector.URL, "http://"),
		Insecure: true,
		Sampler:  "always_on",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, span := StartToolSpan(context.Background(), "kretto_get_job")
	span.End()

	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case path := <-requests:
		if path != otlpTracesPath {
			t.Errorf("collector path = %q, want %s", path, otlpTracesPath)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the collector received no spans: the host:port endpoint is not wired")
	}
}

// TestNewTransport_ClientSpan checks the client span contract of the outgoing requests: the span is
// a GET client span with the target attributes and the response status, its parent is the calling
// span, the request carries the traceparent of the client span (not of the caller), and a transport
// failure marks the span as an error
func TestNewTransport_ClientSpan(t *testing.T) {
	recorder := withRecordingTracer(t)

	var gotTraceParent string
	transport := NewTransport(roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		gotTraceParent = req.Header.Get("Traceparent")

		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	}))

	ctx, parent := StartToolSpan(context.Background(), "kretto_get_job")
	defer parent.End()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://kretto.example:8080/api/v1/jobs/task-1", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	_ = resp.Body.Close()

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1 client span", len(spans))
	}

	clientSpan := spans[0]
	if clientSpan.Name() != http.MethodGet || clientSpan.SpanKind() != trace.SpanKindClient {
		t.Errorf("span = %s/%v, want GET/client", clientSpan.Name(), clientSpan.SpanKind())
	}
	if clientSpan.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("client span parent = %s, want the calling span %s", clientSpan.Parent().SpanID(), parent.SpanContext().SpanID())
	}
	if !strings.HasPrefix(gotTraceParent, "00-"+clientSpan.SpanContext().TraceID().String()+"-"+clientSpan.SpanContext().SpanID().String()+"-") {
		t.Errorf("Traceparent = %q, want the client span %s/%s", gotTraceParent, clientSpan.SpanContext().TraceID(), clientSpan.SpanContext().SpanID())
	}
	if clientSpan.Status().Code != codes.Error {
		t.Errorf("span status = %v, want error for the 404 answer", clientSpan.Status())
	}

	attributes := map[attribute.Key]any{}
	for _, kv := range clientSpan.Attributes() {
		attributes[kv.Key] = kv.Value.AsInterface()
	}
	if attributes[semconv.HTTPResponseStatusCodeKey] != int64(http.StatusNotFound) {
		t.Errorf("http.response.status_code = %v, want 404", attributes[semconv.HTTPResponseStatusCodeKey])
	}

	failing := NewTransport(roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}))

	if _, err := failing.RoundTrip(req); err == nil {
		t.Fatalf("RoundTrip: expected an error, got nil")
	}

	failedSpanFound := false
	for _, span := range recorder.Ended() {
		if span.Name() != http.MethodGet || span.SpanKind() != trace.SpanKindClient || len(span.Events()) == 0 {
			continue
		}
		failedSpanFound = true
		if span.Status().Code != codes.Error {
			t.Errorf("failed span status = %v, want error", span.Status())
		}
	}
	if !failedSpanFound {
		t.Errorf("no failed client span with the recorded error")
	}
}

// writePEMFile writes the PEM data into a temporary file and returns its path
func writePEMFile(t *testing.T, name string, pemData []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pemData, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}

	return path
}

// newClientCertificate creates a self-signed certificate usable as an mTLS client certificate: it
// is its own trust anchor, so the collector verifies it against a pool with the same certificate
func newClientCertificate(t *testing.T) (certPEM, keyPEM []byte, cert *x509.Certificate) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kretto-mcp"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), cert
}

// TestNew_OTLP_TLS_Collector checks the OTLP CA wiring: an https collector behind a certificate of
// a private CA is trusted through the CA file (OTEL_EXPORTER_OTLP_CERTIFICATE / -otlp-certificate),
// so the exports reach it
func TestNew_OTLP_TLS_Collector(t *testing.T) {
	requests := make(chan string, 4)
	collector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	caFile := writePEMFile(t, "ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: collector.Certificate().Raw}))

	prevProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	provider, err := New(context.Background(), log.Nop(), Options{
		Protocol:        protocolHTTP,
		Endpoint:        collector.URL,
		Sampler:         "always_on",
		CertificateFile: caFile,
		ReloadInterval:  10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, span := StartToolSpan(context.Background(), "kretto_get_job")
	span.End()

	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case path := <-requests:
		if path != otlpTracesPath {
			t.Errorf("collector path = %q, want %s", path, otlpTracesPath)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the TLS collector received no spans: the CA file is not wired")
	}
}

// TestNew_OTLP_TLS_ClientCertificate checks the OTLP mTLS wiring: the collector requires a client
// certificate, and the exports arrive only when the certificate and its key from the files are
// presented
func TestNew_OTLP_TLS_ClientCertificate(t *testing.T) {
	certPEM, keyPEM, clientCert := newClientCertificate(t)

	clientCAs := x509.NewCertPool()
	clientCAs.AddCert(clientCert)

	requests := make(chan string, 4)
	collector := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	collector.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientCAs}
	collector.StartTLS()
	defer collector.Close()

	caFile := writePEMFile(t, "ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: collector.Certificate().Raw}))
	certFile := writePEMFile(t, "client.pem", certPEM)
	keyFile := writePEMFile(t, "client.key", keyPEM)

	prevProvider := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	provider, err := New(context.Background(), log.Nop(), Options{
		Protocol:              protocolHTTP,
		Endpoint:              collector.URL,
		Sampler:               "always_on",
		CertificateFile:       caFile,
		ClientCertificateFile: certFile,
		ClientKeyFile:         keyFile,
		ReloadInterval:        10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, span := StartToolSpan(context.Background(), "kretto_get_job")
	span.End()

	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case path := <-requests:
		if path != otlpTracesPath {
			t.Errorf("collector path = %q, want %s", path, otlpTracesPath)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the mTLS collector received no spans: the client certificate is not wired")
	}
}

// TestNew_TLSStateRejectsPlainHTTPEndpoint checks the fail-fast contract: the certificate files
// with a plain HTTP endpoint (-otlp-insecure or an http:// URL) are an error, because the OTLP
// exporter cannot apply a TLS client configuration there; the stdout protocol needs no TLS state
func TestNew_TLSStateRejectsPlainHTTPEndpoint(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{
			name: "insecure flag",
			opts: Options{Protocol: protocolHTTP, Endpoint: "collector:4318", Insecure: true, CertificateFile: "ca.pem"},
		},
		{
			name: "http URL",
			opts: Options{Protocol: protocolHTTP, Endpoint: "http://collector:4318", CertificateFile: "ca.pem"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prevProvider := otel.GetTracerProvider()
			t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

			if _, err := New(context.Background(), log.Nop(), tc.opts); err == nil {
				t.Fatalf("New: expected an error, got nil")
			} else if !strings.Contains(err.Error(), "plain HTTP") {
				t.Errorf("New error = %v, want the plain HTTP refusal", err)
			}
		})
	}

	if state, err := newOTLPTLSState(Options{Protocol: protocolStdout, CertificateFile: "ca.pem"}); err != nil || state != nil {
		t.Errorf("newOTLPTLSState(stdout) = (%+v, %v), want (nil, nil)", state, err)
	}
}

// TestPropagation_Helpers checks the contracts the tools rely on: a tool span yields a W3C
// traceparent that carries its trace id, InjectHTTP puts the same header into an outgoing request,
// LogFields exposes trace_id/span_id, and without a span all three stay empty
func TestPropagation_Helpers(t *testing.T) {
	withRecordingTracer(t)

	ctx, span := StartToolSpan(context.Background(), "kretto_create_job")
	spanContext := span.SpanContext()

	traceParent := TraceParent(ctx)
	if !strings.HasPrefix(traceParent, "00-"+spanContext.TraceID().String()+"-"+spanContext.SpanID().String()+"-") {
		t.Errorf("TraceParent = %q, want the W3C header of the tool span %s/%s", traceParent, spanContext.TraceID(), spanContext.SpanID())
	}

	header := http.Header{}
	InjectHTTP(ctx, header)
	if got := header.Get("Traceparent"); got != traceParent {
		t.Errorf("injected Traceparent = %q, want %q", got, traceParent)
	}

	fields := LogFields(ctx)
	if len(fields) != 4 || fields[0] != "trace_id" || fields[1] != spanContext.TraceID().String() ||
		fields[2] != "span_id" || fields[3] != spanContext.SpanID().String() {
		t.Errorf("LogFields = %v, want trace_id/span_id of the tool span", fields)
	}

	span.End()

	if got := TraceParent(context.Background()); got != "" {
		t.Errorf("TraceParent without a span = %q, want empty", got)
	}
	if got := LogFields(context.Background()); got != nil {
		t.Errorf("LogFields without a span = %v, want nil", got)
	}

	emptyHeader := http.Header{}
	InjectHTTP(context.Background(), emptyHeader)
	if got := emptyHeader.Get("Traceparent"); got != "" {
		t.Errorf("InjectHTTP without a span set Traceparent = %q, want none", got)
	}
}

// TestNewHandler_ContinuesTraceAndRecordsStatus checks the HTTP middleware contract: the incoming
// W3C traceparent becomes the parent of the request span (POST /mcp), the handler sees the span in
// its context, and a 4xx/5xx answer marks the span as an error; a request without traceparent
// starts a root span
func TestNewHandler_ContinuesTraceAndRecordsStatus(t *testing.T) {
	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"

	cases := []struct {
		name          string
		incomingTrace string
		status        int
		wantParent    bool
		wantError     bool
	}{
		{
			name:          "continues the incoming trace on success",
			incomingTrace: "00-" + incomingTraceID + "-00f067aa0ba902b7-01",
			status:        http.StatusOK,
			wantParent:    true,
		},
		{
			name:          "no incoming trace makes a root span and 5xx is an error",
			incomingTrace: "",
			status:        http.StatusInternalServerError,
			wantParent:    false,
			wantError:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := withRecordingTracer(t)

			var handlerTraceID trace.TraceID
			handler := NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handlerTraceID = trace.SpanContextFromContext(r.Context()).TraceID()
				w.WriteHeader(tc.status)
			}))

			req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			if tc.incomingTrace != "" {
				req.Header.Set("traceparent", tc.incomingTrace)
			}
			handler.ServeHTTP(httptest.NewRecorder(), req)

			spans := recorder.Ended()
			if len(spans) != 1 {
				t.Fatalf("ended spans = %d, want 1", len(spans))
			}

			got := spans[0]
			if got.Name() != "POST /mcp" {
				t.Errorf("span name = %q, want POST /mcp", got.Name())
			}
			if got.SpanKind() != trace.SpanKindServer {
				t.Errorf("span kind = %v, want server", got.SpanKind())
			}
			if handlerTraceID != got.SpanContext().TraceID() {
				t.Errorf("handler trace id = %s, span trace id = %s: the span is not in the handler context", handlerTraceID, got.SpanContext().TraceID())
			}

			if tc.wantParent {
				if got.Parent().TraceID().String() != incomingTraceID {
					t.Errorf("parent trace id = %s, want the incoming trace id %s", got.Parent().TraceID(), incomingTraceID)
				}
			} else if got.Parent().IsValid() {
				t.Errorf("parent span context is valid, want a root span")
			}

			if tc.wantError && got.Status().Code != codes.Error {
				t.Errorf("span status = %v, want error", got.Status())
			}
			if !tc.wantError && got.Status().Code == codes.Error {
				t.Errorf("span status = %v, want no error", got.Status())
			}
		})
	}
}
