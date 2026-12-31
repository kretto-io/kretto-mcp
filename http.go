package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	conf "kretto-mcp/config"
	"kretto-mcp/internal/kretto"
	"kretto-mcp/internal/ratelimit"
	"kretto-mcp/internal/tlsconfig"
	"kretto-mcp/internal/tlsconfig/hotreload"
	"kretto-mcp/internal/tracing"
	"kretto-mcp/log"
)

const (
	// mcpEndpointPath is where the Streamable HTTP transport is served
	mcpEndpointPath = "/mcp"
	// healthEndpointPath answers liveness and readiness probes
	healthEndpointPath = "/healthz"
	// httpReadHeaderTimeout bounds how long a client may take to send the request headers
	httpReadHeaderTimeout = 10 * time.Second
	// httpIdleTimeout closes a keep-alive connection that waits for the next request for this long
	httpIdleTimeout = 120 * time.Second
	// httpShutdownTimeout limits how long in-flight requests may finish on shutdown
	httpShutdownTimeout = 5 * time.Second
)

// serverCtxKey carries the MCP server picked for the request by the tool profile middleware
type serverCtxKey struct{}

var (
	// authFailureLimit is the number of rejected requests after which an address is blocked
	authFailureLimit = ratelimit.DefaultAttempts
	// authFailureWindow is the span the rejected requests are counted in
	authFailureWindow = ratelimit.DefaultWindow

	errInvalidToken = errors.New("invalid bearer token")
)

// newHTTPHandler builds the HTTP surface of the server: the MCP Streamable HTTP endpoint and the
// health probe. defaultServer serves every MCP client without a tool profile, profiles are the
// servers of the -http-tool-profiles clients, client resolves the API client name of the bearer token
func newHTTPHandler(defaultServer *mcp.Server, profiles map[string]*mcp.Server, client *kretto.Client, logger log.Logger, cfg conf.HTTPConfiguration) http.Handler {
	if cfg.ForwardToken {
		// The middleware runs before the tool handler and puts the caller token into the context
		// of every kretto call of the request
		defaultServer.AddReceivingMiddleware(forwardTokenMiddleware)

		for _, server := range profiles {
			server.AddReceivingMiddleware(forwardTokenMiddleware)
		}
	}

	httpLog := logger.WithComponent("http")

	// ips resolves the client address: the peer address, or the forwarded one behind a trusted proxy
	ips := func(r *http.Request) string {
		return ratelimit.ClientIP(r, cfg.TrustedProxies)
	}

	handler := http.Handler(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if server, ok := serverFromContext(r.Context()); ok {
			return server
		}

		return defaultServer
	}, &mcp.StreamableHTTPOptions{
		SessionTimeout: cfg.SessionTimeout,
		Stateless:      cfg.Stateless,
	}))

	var limiter *ratelimit.Limiter
	if cfg.ForwardToken || cfg.AuthToken != "" || httpExtension.AuthConfigured() {
		limiter = ratelimit.New(ratelimit.Options{
			Attempts: authFailureLimit,
			Window:   authFailureWindow,
		})
	}

	if len(profiles) > 0 {
		handler = profileMiddleware(profiles, defaultServer, handler)
	}

	switch {
	case httpExtension.AuthConfigured():
		handler = extensionAuthMiddleware(limiter, ips, httpLog, handler)

	case cfg.ForwardToken:
		handler = requireTokenMiddleware(newClientResolver(client), limiter, ips, httpLog, handler)

	case cfg.AuthToken != "":
		handler = authMiddleware(cfg, limiter, ips, httpLog, handler)
	}

	if limiter != nil {
		handler = authFailureMiddleware(limiter, ips, httpLog, handler)
	}

	// Cross-origin protection rejects browser cross-origin calls (DNS rebinding, drive-by pages);
	// non-browser clients without an Origin header pass through
	protection := http.NewCrossOriginProtection()

	mux := http.NewServeMux()
	mux.Handle(mcpEndpointPath, tracing.NewHandler(protection.Handler(handler)))
	mux.HandleFunc(healthEndpointPath, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	return mux
}

// profileMiddleware picks the MCP server of the session by the kretto API client name of the caller
func profileMiddleware(profiles map[string]*mcp.Server, defaultServer *mcp.Server, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server := defaultServer
		if name := callerName(r.Context()); name != "" {
			if profile, ok := profiles[name]; ok {
				server = profile
			}
		}

		next.ServeHTTP(w, r.WithContext(withServer(r.Context(), server)))
	})
}

// requireTokenMiddleware authenticates the MCP request with its bearer token: the token is checked
// through kretto (GET /api/v1/auth/status) and the caller identity is handed to the SDK. The SDK
// binds the session to the identity and rejects a request whose token belongs to another caller
// with 403 (session user mismatch). A missing or invalid token answers 401, an unreachable
// auth/status answers 500
func requireTokenMiddleware(resolver *clientResolver, limiter *ratelimit.Limiter, ips func(*http.Request) string, httpLog log.Logger, next http.Handler) http.Handler {
	verifier := func(ctx context.Context, token string, req *http.Request) (*auth.TokenInfo, error) {
		addr := ips(req)

		name, err := resolver.apiClientName(ctx, token)
		if err != nil {
			if errors.Is(err, errInvalidToken) {
				limiter.Failed(addr)

				return nil, fmt.Errorf("%w: kretto rejected the token", auth.ErrInvalidToken)
			}

			traceLog(httpLog, ctx).WarnwCtx(ctx, "", "Resolving the kretto API client failed", "error", err)

			return nil, errors.New("kretto API client identity is unavailable")
		}

		limiter.Reset(addr)

		return &auth.TokenInfo{
			UserID: clientIdentity(token, name),
			Extra: map[string]any{
				clientNameKey: name,
			},
		}, nil
	}

	return auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
		AllowMissingExpiration: true,
	})(next)
}

// authMiddleware enforces the static gate token of the MCP endpoint: every request must present it,
// and the gate token never leaves the server. With neither the gate token nor the token forwarding
// the endpoint stays open, which the configuration allows on loopback addresses only
func authMiddleware(cfg conf.HTTPConfiguration, limiter *ratelimit.Limiter, ips func(*http.Request) string, httpLog log.Logger, next http.Handler) http.Handler {
	if cfg.AuthToken == "" {
		return next
	}

	// The gate token is compared by digest
	gateDigest := sha256.Sum256([]byte(cfg.AuthToken))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenDigest := sha256.Sum256([]byte(bearerToken(r.Header)))
		if subtle.ConstantTimeCompare(tokenDigest[:], gateDigest[:]) != 1 {
			limiter.Failed(ips(r))
			rejectUnauthorized(w, r, httpLog, ips(r), "invalid bearer token")

			return
		}

		limiter.Reset(ips(r))
		next.ServeHTTP(w, r)
	})
}

// authFailureMiddleware answers 429 with Retry-After while the address is blocked by the limiter
func authFailureMiddleware(limiter *ratelimit.Limiter, ips func(*http.Request) string, httpLog log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if blocked, retryAfter := limiter.Blocked(ips(r)); blocked {
			traceLog(httpLog, r.Context()).WarnwCtx(r.Context(), "", "MCP HTTP request rate limited", "client_ip", ips(r))

			seconds := int(retryAfter.Seconds())
			if seconds < 1 {
				seconds = 1
			}

			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			http.Error(w, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// forwardTokenMiddleware puts the bearer token of the MCP HTTP request into the context of the
// tool handler, so the kretto client calls of this request use the token of the caller instead of
// the configured one
func forwardTokenMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if extra := req.GetExtra(); extra != nil {
			if token := bearerToken(extra.Header); token != "" {
				ctx = kretto.WithToken(ctx, token)
			}
		}

		return next(ctx, method, req)
	}
}

// extensionAuthMiddleware authenticates the MCP request through an extension sign-in method
func extensionAuthMiddleware(limiter *ratelimit.Limiter, ips func(*http.Request) string, httpLog log.Logger, next http.Handler) http.Handler {
	verifier := func(ctx context.Context, token string, req *http.Request) (*auth.TokenInfo, error) {
		addr := ips(req)

		name, ok := httpExtension.Authenticate(ctx, token)
		if !ok {
			limiter.Failed(addr)

			return nil, fmt.Errorf("%w: the extension rejected the token", auth.ErrInvalidToken)
		}

		limiter.Reset(addr)

		return &auth.TokenInfo{
			UserID: clientIdentity(token, name),
			Extra: map[string]any{
				clientNameKey: name,
			},
		}, nil
	}

	return auth.RequireBearerToken(verifier, &auth.RequireBearerTokenOptions{
		AllowMissingExpiration: true,
	})(next)
}

// traceLog returns the HTTP logger with the trace_id/span_id of the request span
func traceLog(httpLog log.Logger, ctx context.Context) log.Logger {
	return httpLog.With(tracing.LogFields(ctx)...)
}

// bearerToken extracts the token of an Authorization: Bearer header
func bearerToken(header http.Header) string {
	const prefix = "bearer "

	value := header.Get("Authorization")
	if len(value) <= len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return ""
	}

	return strings.TrimSpace(value[len(prefix):])
}

// rejectUnauthorized answers 401 and logs the refusal without the presented token
func rejectUnauthorized(w http.ResponseWriter, r *http.Request, httpLog log.Logger, clientIP, reason string) {
	traceLog(httpLog, r.Context()).WarnwCtx(r.Context(), "", "MCP HTTP request rejected", "reason", reason, "client_ip", clientIP)

	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
}

// runHTTP serves the MCP server over Streamable HTTP until ctx is cancelled or the listener fails
func runHTTP(ctx context.Context, defaultServer *mcp.Server, profiles map[string]*mcp.Server, client *kretto.Client, logger log.Logger, cfg conf.HTTPConfiguration) error {
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           newHTTPHandler(defaultServer, profiles, client, logger, cfg),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}

	serve := srv.ListenAndServe

	if cfg.TLSCert != "" {
		tlsConfig, stopReload, err := newMCPTLSConfig(ctx, cfg.TLSCert, cfg.TLSKey, conf.Config.TLSReloadInterval, logger)
		if err != nil {
			return err
		}
		defer stopReload()

		srv.TLSConfig = tlsConfig

		serve = func() error {
			return srv.ListenAndServeTLS("", "")
		}
	}

	errCh := make(chan error, 1)

	go func() {
		errCh <- serve()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}

		return fmt.Errorf("serving MCP over HTTP on %s: %w", cfg.Addr, err)

	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
		defer cancel()

		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutting the MCP HTTP server down: %w", err)
		}

		return nil
	}
}

// newMCPTLSConfig builds the TLS configuration of the MCP HTTPS endpoint
func newMCPTLSConfig(ctx context.Context, certFile, keyFile string, reloadInterval time.Duration, logger log.Logger) (*tls.Config, func(), error) {
	material, err := tlsconfig.LoadServerCertificate(certFile, keyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("MCP TLS: %w", err)
	}

	source := hotreload.NewSource(material, hotreload.Options{
		Name:      "MCP TLS",
		Component: "http",
		CertFile:  certFile,
		KeyFile:   keyFile,
		Interval:  reloadInterval,
	})

	reloadCtx, cancel := context.WithCancel(ctx)

	if source != nil {
		go source.Run(reloadCtx, logger)
	}

	return tlsconfig.NewServer(tlsconfig.Options{}, source.Get), cancel, nil
}

// withServer returns a context carrying the MCP server of the request
func withServer(ctx context.Context, server *mcp.Server) context.Context {
	return context.WithValue(ctx, serverCtxKey{}, server)
}

// serverFromContext returns the MCP server picked for the request
func serverFromContext(ctx context.Context) (*mcp.Server, bool) {
	server, ok := ctx.Value(serverCtxKey{}).(*mcp.Server)

	return server, ok
}

// callerName returns the kretto API client name of the authenticated caller
func callerName(ctx context.Context) string {
	tokenInfo := auth.TokenInfoFromContext(ctx)
	if tokenInfo == nil {
		return ""
	}

	name, _ := tokenInfo.Extra[clientNameKey].(string)

	return name
}
