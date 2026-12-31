package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	conf "kretto-mcp/config"
	"kretto-mcp/internal/kretto"
	"kretto-mcp/internal/metrics"
	"kretto-mcp/internal/tracing"
	"kretto-mcp/log"
	"kretto-mcp/version"
)

const (
	tracingShutdownTimeout = 5 * time.Second
)

func main() {
	exitCode := 0

	bootstrapLog := log.NewFromEnv()

	defer func() {
		if r := recover(); r != nil {
			bootstrapLog.Errorw("FATAL PANIC", "panic", r, "stack", string(debug.Stack()))
		}

		_ = bootstrapLog.ZapLogger().Sync()
		os.Exit(exitCode)
	}()

	if err := run(); err != nil {
		exitCode = 1
		bootstrapLog.Errorw("Application failed", "error", err)
	}
}

func run() error {
	if err := conf.InitConfig(os.Args[1:]); err != nil {
		return err
	}

	logger := log.New(log.Options{
		Level:    conf.Config.Log.Level,
		Encoding: conf.Config.Log.Encoding,
	})

	defer func() {
		logger.ZapLogger().Sync()
	}()

	if conf.Config.Kretto.InsecureURL() {
		logger.Warnw("kretto API is called over plain HTTP: the bearer token travels unencrypted", "kretto_url", conf.Config.Kretto.URL)
	}

	if conf.Config.HTTP.PlainHTTPOnPublicAddr() {
		logger.Warnw("MCP endpoint is served over plain HTTP on a non-loopback address: terminate TLS in front (ingress, gateway or service mesh), or set -http-tls-cert/-http-tls-key", "http_addr", conf.Config.HTTP.Addr)
	}

	if conf.Config.HTTP.Stateless {
		logger.Warnw("MCP HTTP sessions are disabled (http-stateless); no Mcp-Session-Id is issued, GET /mcp answers 405, http-session-timeout is ignored", "http_addr", conf.Config.HTTP.Addr)
	}

	tracingProvider, err := tracing.New(context.Background(), logger, tracing.Options{
		Protocol:              conf.Config.Tracing.Protocol,
		Endpoint:              conf.Config.Tracing.Endpoint,
		Insecure:              conf.Config.Tracing.Insecure,
		Sampler:               conf.Config.Tracing.Sampler,
		SamplerArg:            conf.Config.Tracing.SamplerArg,
		ServiceVersion:        version.Release,
		CertificateFile:       conf.Config.Tracing.CertificateFile,
		ClientCertificateFile: conf.Config.Tracing.ClientCertificateFile,
		ClientKeyFile:         conf.Config.Tracing.ClientKeyFile,
		ReloadInterval:        conf.Config.TLSReloadInterval,
	})
	if err != nil {
		return fmt.Errorf("tracing init: %w", err)
	}

	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), tracingShutdownTimeout)
		defer cancel()

		if err := tracingProvider.Shutdown(shutdownCtx); err != nil {
			logger.Warnw("Tracing shutdown failed", "error", err)
		}
	}()

	m := metrics.New(metrics.Options{
		Version: version.Release,
		Commit:  version.Commit,
	})

	if _, stopMetrics, err := startMetricsServer(conf.Config.Metrics.Addr, m.Handler(), logger); err != nil {
		return fmt.Errorf("metrics server: %w", err)
	} else {
		defer stopMetrics()
	}

	client, err := kretto.NewClient(conf.Config.Kretto.URL, conf.Config.Kretto.Token, kretto.WithObserver(m))
	if err != nil {
		return fmt.Errorf("kretto client: %w", err)
	}

	logger.Infow("MCP server starting", "release", version.Release, "commit", version.Commit, "build_time", version.BuildTime, "kretto_url", conf.Config.Kretto.URL,
		"http_addr", conf.Config.HTTP.Addr, "http_tls", conf.Config.HTTP.TLSCert != "", "http_forward_token", conf.Config.HTTP.ForwardToken, "http_auth_enabled", conf.Config.HTTP.AuthToken != "",
		"http_tool_profiles", slices.Sorted(maps.Keys(conf.Config.HTTP.ToolProfiles)), "http_stateless", conf.Config.HTTP.Stateless,
		"tracing_enabled", conf.Config.Tracing.Enabled(), "tracing_protocol", conf.Config.Tracing.Protocol,
		"metrics_addr", conf.Config.Metrics.Addr,
		"tool_contours", conf.Config.Tools.Contours, "tool_write_contours", conf.Config.Tools.Write)

	if err := runTransport(client, logger, newServerWithMetrics(client, logger, conf.Config.Tools, m), m); err != nil {
		return err
	}

	return nil
}

// newServer builds the MCP server without metrics (tests)
func newServer(client *kretto.Client, logger log.Logger, tools conf.ToolsConfiguration) *mcp.Server {
	return newServerWithMetrics(client, logger, tools, nil)
}

// optionalString turns an empty filter value into "no filter"
func optionalString(v string) *string {
	if v == "" {
		return nil
	}

	return &v
}

// optionalInt turns zero into "no filter": page and page_size are 1-based in the specification
func optionalInt(v int) *int {
	if v == 0 {
		return nil
	}

	return &v
}

// requireTaskID rejects an empty or blank task id before any HTTP request is sent
func requireTaskID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("id is required: empty id is not accepted")
	}

	return nil
}

// requireTaskType rejects an empty Action name before any HTTP request is sent
func requireTaskType(taskType string) error {
	if strings.TrimSpace(taskType) == "" {
		return errors.New("type is required: empty Action name is not accepted")
	}

	return nil
}

// requirePositivePaging rejects a negative page or page_size before any HTTP request is sent.
// Zero means "use the specification default": both fields are 1-based
func requirePositivePaging(page, pageSize int) error {
	if page < 0 || pageSize < 0 {
		return errors.New("page and page_size must be positive integers")
	}

	return nil
}

// clientInfo returns the MCP client name and version from the session initialization params
func clientInfo(req *mcp.CallToolRequest) (name, version string) {
	if req == nil || req.Session == nil {
		return "", ""
	}

	params := req.Session.InitializeParams()
	if params == nil || params.ClientInfo == nil {
		return "", ""
	}

	return params.ClientInfo.Name, params.ClientInfo.Version
}

// runTransport serves the server over the configured transport: Streamable HTTP when a listen address is set, stdio otherwise
func runTransport(client *kretto.Client, logger log.Logger, server *mcp.Server, m *metrics.Metrics) error {
	if conf.Config.HTTP.Addr == "" {
		return server.Run(context.Background(), &mcp.StdioTransport{})
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runHTTP(ctx, server, newProfileServers(client, logger, conf.Config.HTTP.ToolProfiles, m), client, logger, conf.Config.HTTP)
}

// newProfileServers builds one MCP server per configured tool profile
func newProfileServers(client *kretto.Client, logger log.Logger, profiles map[string]conf.ToolsConfiguration, m *metrics.Metrics) map[string]*mcp.Server {
	servers := make(map[string]*mcp.Server, len(profiles))

	for name, tools := range profiles {
		servers[name] = newServerWithMetrics(client, logger, tools, m)
	}

	return servers
}

// startMetricsServer binds the metrics listener and serves the /metrics endpoint in the background
func startMetricsServer(addr string, handler http.Handler, logger log.Logger) (string, func(), error) {
	if addr == "" {
		return "", func() {}, nil
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return "", nil, fmt.Errorf("listen %s: %w", addr, err)
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
	}

	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Errorw("Metrics server stopped with an error", "error", err)
		}
	}()

	stop := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
		defer cancel()

		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Warnw("Metrics server shutdown failed", "error", err)
		}
	}

	return listener.Addr().String(), stop, nil
}

// newServerWithMetrics builds the MCP server and registers the tools allowed by the configuration
func newServerWithMetrics(client *kretto.Client, logger log.Logger, tools conf.ToolsConfiguration, m *metrics.Metrics) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "kretto-mcp",
		Version: version.Release,
	}, nil)

	addTools(server, client, logger.WithComponent("tools"), tools, m)

	return server
}
