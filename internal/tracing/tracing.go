package tracing

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"kretto-mcp/internal/tlsconfig"
	"kretto-mcp/internal/tlsconfig/hotreload"
	"kretto-mcp/log"
)

const (
	// protocolHTTP exports spans over OTLP/HTTP
	protocolHTTP = "http"
	// protocolStdout prints spans to stderr (never stdout: it carries the MCP stdio protocol)
	protocolStdout = "stdout"

	// serviceName is the service.name resource attribute of the spans
	serviceName = "kretto-mcp"

	// toolAttributeName is the span attribute that names the MCP tool of the call
	toolAttributeName = "mcp.tool.name"

	// otlpTracesPath is the OTLP/HTTP path the traces are posted to
	otlpTracesPath = "/v1/traces"

	otlpTLSComponentName = "otlp_tls"
)

// Options is the tracing configuration
type Options struct {
	// Protocol is the exporter protocol: http or stdout
	Protocol string
	// Endpoint is the OTLP collector address (host:port or a URL); empty disables tracing
	Endpoint string
	// Insecure sends spans over plain HTTP
	Insecure bool
	// Sampler is always_on, always_off, traceidratio or parentbased_traceidratio
	Sampler string
	// SamplerArg is the ratio of the ratio samplers (0..1)
	SamplerArg float64
	// ServiceVersion is the release of the server stamped into the resource
	ServiceVersion string
	// CertificateFile is the PEM file with the CA certificates of the OTLP collector
	CertificateFile string
	// ClientCertificateFile is the PEM file with the client certificate of the OTLP mTLS
	ClientCertificateFile string
	// ClientKeyFile is the PEM file with the private key of the OTLP mTLS client certificate
	ClientKeyFile string
	// ReloadInterval is the period the TLS material files are checked for changes
	ReloadInterval time.Duration
}

// Provider owns the TracerProvider of the server: a disabled provider has nothing to shut down
type Provider struct {
	provider *sdktrace.TracerProvider

	// stopReloader cancels the TLS material reloader of the exporter
	stopReloader context.CancelFunc
}

// statusRecorder captures the response status code of the wrapped handler
type statusRecorder struct {
	http.ResponseWriter
	status int
}

// roundTripperFunc adapts a function to the http.RoundTripper interface
type roundTripperFunc func(*http.Request) (*http.Response, error)

// otlpTLSState is the TLS state of the OTLP exporter
type otlpTLSState struct {
	config *tls.Config
	source *hotreload.Source
}

// New installs the W3C trace context propagator and, when tracing is configured
func New(ctx context.Context, logger log.Logger, opts Options) (*Provider, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	if opts.Endpoint == "" && opts.Protocol != protocolStdout {
		logger.Infow("Tracing is disabled: OTEL_EXPORTER_OTLP_ENDPOINT is empty")

		return &Provider{}, nil
	}

	tlsState, err := newOTLPTLSState(opts)
	if err != nil {
		return nil, err
	}

	exporter, err := newExporter(ctx, opts, tlsState)
	if err != nil {
		return nil, err
	}

	sampler, err := newSampler(opts.Sampler, opts.SamplerArg)
	if err != nil {
		_ = exporter.Shutdown(ctx)

		return nil, err
	}

	res, err := resource.New(ctx, resource.WithAttributes(
		semconv.ServiceName(serviceName),
		semconv.ServiceVersion(opts.ServiceVersion),
	), resource.WithHost())

	if err != nil {
		return nil, fmt.Errorf("tracing resource: %w", err)
	}

	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res), sdktrace.WithSampler(sampler))
	otel.SetTracerProvider(provider)

	result := &Provider{
		provider: provider,
	}

	if tlsState != nil && tlsState.source != nil {
		reloadCtx, cancel := context.WithCancel(ctx)
		result.stopReloader = cancel

		go tlsState.source.Run(reloadCtx, logger)
	}

	return result, nil
}

// Shutdown flushes the pending spans and stops the exporter; a disabled provider is a no-op
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}

	if p.stopReloader != nil {
		p.stopReloader()
	}

	if p.provider == nil {
		return nil
	}

	return p.provider.Shutdown(ctx)
}

// Tracer returns the tracer of the server
func Tracer() trace.Tracer {
	return otel.Tracer(serviceName)
}

// StartToolSpan starts the server span of one tool call
func StartToolSpan(ctx context.Context, tool string) (context.Context, trace.Span) {
	return Tracer().Start(ctx, "tool "+tool,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String(toolAttributeName, tool)))
}

// InjectHTTP puts the W3C trace context of ctx into the headers of an outgoing HTTP request
func InjectHTTP(ctx context.Context, header http.Header) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(header))
}

// TraceParent returns the W3C traceparent of the span in ctx, or an empty string when ctx carries no valid span
func TraceParent(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)

	return carrier["traceparent"]
}

// LogFields returns the trace_id and span_id log fields of the span in ctx
func LogFields(ctx context.Context) []any {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return nil
	}

	return []any{"trace_id", spanContext.TraceID().String(), "span_id", spanContext.SpanID().String()}
}

// NewHandler wraps an HTTP handler with a server span
func NewHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))

		route := r.URL.Path
		ctx, span := Tracer().Start(ctx, r.Method+" "+route,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				semconv.HTTPRequestMethodKey.String(r.Method),
				semconv.HTTPRoute(route),
			))
		defer span.End()

		recorder := &statusRecorder{
			ResponseWriter: w,
			status:         http.StatusOK,
		}
		next.ServeHTTP(recorder, r.WithContext(ctx))

		span.SetAttributes(semconv.HTTPResponseStatusCode(recorder.status))
		if recorder.status >= http.StatusBadRequest {
			span.SetStatus(codes.Error, http.StatusText(recorder.status))
		}
	})
}

// NewTransport wraps an http.RoundTripper with a client span per outgoing request
func NewTransport(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}

	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		attributes := []attribute.KeyValue{
			semconv.HTTPRequestMethodKey.String(req.Method),
			semconv.ServerAddress(req.URL.Hostname()),
			semconv.URLPath(req.URL.Path),
		}

		if port, err := strconv.Atoi(req.URL.Port()); err == nil {
			attributes = append(attributes, semconv.ServerPort(port))
		}

		ctx, span := Tracer().Start(req.Context(), req.Method, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attributes...))
		defer span.End()

		req = req.Clone(ctx)
		InjectHTTP(ctx, req.Header)

		resp, err := next.RoundTrip(req)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())

			return nil, err
		}

		span.SetAttributes(semconv.HTTPResponseStatusCode(resp.StatusCode))
		if resp.StatusCode >= http.StatusBadRequest {
			span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
		}

		return resp, nil
	})
}

// WriteHeader records the status code and passes it to the wrapped writer
func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap returns the wrapped writer
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// newExporter builds the span exporter of the configured protocol
func newExporter(ctx context.Context, opts Options, tlsState *otlpTLSState) (sdktrace.SpanExporter, error) {
	switch opts.Protocol {
	case protocolStdout:
		return stdouttrace.New(stdouttrace.WithWriter(os.Stderr), stdouttrace.WithPrettyPrint())

	case protocolHTTP:
		httpOptions := make([]otlptracehttp.Option, 0, 3)

		if strings.Contains(opts.Endpoint, "://") {
			tracesURL, err := otlpTracesURL(opts.Endpoint)
			if err != nil {
				return nil, err
			}
			httpOptions = append(httpOptions, otlptracehttp.WithEndpointURL(tracesURL))
		} else {
			httpOptions = append(httpOptions, otlptracehttp.WithEndpoint(opts.Endpoint))
		}

		if tlsState != nil && tlsState.config != nil {
			httpOptions = append(httpOptions, otlptracehttp.WithTLSClientConfig(tlsState.config))
		}

		if opts.Insecure {
			httpOptions = append(httpOptions, otlptracehttp.WithInsecure())
		}

		return otlptracehttp.New(ctx, httpOptions...)

	default:
		return nil, fmt.Errorf("unsupported OTLP protocol %q: use %s or %s", opts.Protocol, protocolHTTP, protocolStdout)
	}
}

// otlpTracesURL appends the OTLP/HTTP traces path to the base URL, keeping its scheme and host
func otlpTracesURL(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid OTLP endpoint %q: %w", endpoint, err)
	}

	parsed.Path = strings.TrimRight(parsed.Path, "/") + otlpTracesPath

	return parsed.String(), nil
}

// newSampler maps the OTEL_TRACES_SAMPLER name to the OpenTelemetry sampler
func newSampler(name string, arg float64) (sdktrace.Sampler, error) {
	switch name {
	case "always_on":
		return sdktrace.AlwaysSample(), nil

	case "always_off":
		return sdktrace.NeverSample(), nil

	case "traceidratio":
		return sdktrace.TraceIDRatioBased(arg), nil

	case "parentbased_traceidratio":
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(arg)), nil

	default:
		return nil, fmt.Errorf("unsupported OTEL_TRACES_SAMPLER %q", name)
	}
}

// RoundTrip calls the wrapped function
func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// newOTLPTLSState builds the TLS state of the OTLP exporter
func newOTLPTLSState(opts Options) (*otlpTLSState, error) {
	if opts.Protocol != protocolHTTP {
		return nil, nil
	}

	if insecureEndpoint(opts) {
		if opts.CertificateFile != "" || opts.ClientCertificateFile != "" || opts.ClientKeyFile != "" {
			return nil, fmt.Errorf("OTLP TLS: certificate files are set, but the endpoint is plain HTTP (-otlp-insecure or an http:// URL)")
		}

		return nil, nil
	}

	material, err := tlsconfig.LoadFromFiles(opts.CertificateFile, opts.ClientCertificateFile, opts.ClientKeyFile)
	if err != nil {
		return nil, fmt.Errorf("OTLP TLS: %w", err)
	}

	state := &otlpTLSState{
		config: tlsconfig.New(tlsconfig.Options{}, material),
	}

	state.source = hotreload.NewSource(material, hotreload.Options{
		Name:      "OTLP TLS",
		Component: otlpTLSComponentName,
		CAFile:    opts.CertificateFile,
		CertFile:  opts.ClientCertificateFile,
		KeyFile:   opts.ClientKeyFile,
		Interval:  opts.ReloadInterval,
	})

	if state.source == nil {
		return state, nil
	}

	state.config = state.source.TLSConfig(tlsconfig.Options{})

	return state, nil
}

// insecureEndpoint reports whether the OTLP endpoint is plain HTTP
func insecureEndpoint(opts Options) bool {
	if opts.Insecure {
		return true
	}

	if strings.Contains(opts.Endpoint, "://") {
		parsed, err := url.Parse(opts.Endpoint)

		return err == nil && parsed.Scheme == "http"
	}

	return false
}
