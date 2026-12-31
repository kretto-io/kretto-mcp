package conf

import (
	"flag"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultKrettoURL is the default base URL of the kretto HTTP API
	DefaultKrettoURL = "http://localhost:8080"
	// DefaultHTTPSessionTimeout is the default idle timeout of an MCP HTTP session
	DefaultHTTPSessionTimeout = "30m"
	// DefaultLogLevel is the default log level
	DefaultLogLevel = "info"
	// DefaultLogEncoding is the default log encoding
	DefaultLogEncoding = "json"
	// DefaultTools is the default tool exposure: every contour, read-only
	DefaultTools = "all"
	// DefaultTLSReloadInterval is the default period of the TLS material files check
	DefaultTLSReloadInterval = "1m"

	// Tool contour names: a contour groups the MCP tools of one kretto domain
	ContourJobs       = "jobs"
	ContourExecutions = "executions"
	ContourCronJobs   = "cronjobs"
	ContourActions    = "actions"

	// contourAll is the alias that expands to every contour
	contourAll = "all"

	// contourWriteSuffix adds the write tools of a contour to the exposure
	contourWriteSuffix = ":write"

	// Tracing protocol names of OTEL_EXPORTER_OTLP_PROTOCOL
	TracingProtocolHTTP   = "http"
	TracingProtocolStdout = "stdout"

	DefaultTracingSampler    = "always_on"
	DefaultTracingSamplerArg = 0.5
)

// KrettoConfiguration holds the kretto HTTP API connection settings
type KrettoConfiguration struct {
	URL   string
	Token string
}

// LogConfiguration holds the logging settings
type LogConfiguration struct {
	Level    string
	Encoding string
}

// ToolsConfiguration holds the MCP tool exposure settings
type ToolsConfiguration struct {
	// Contours is the list of contours whose tools are registered (jobs, executions, cronjobs,
	// actions); the tools of a contour that is not listed are not registered at all
	Contours []string
	// Write is the list of contours whose write tools are registered as well; a contour listed
	// only in Contours stays read-only
	Write []string
}

// HTTPConfiguration holds the MCP Streamable HTTP transport settings
type HTTPConfiguration struct {
	// Addr is the listen address of the MCP Streamable HTTP transport in the host:port form
	// (for example "127.0.0.1:8081"); an empty address keeps the stdio transport
	Addr string
	// AuthToken is the bearer token the MCP HTTP clients must present; it protects the endpoint
	// itself and is never forwarded to kretto. An empty value leaves the endpoint without a gate
	AuthToken string
	// ForwardToken makes kretto calls use the bearer token of the MCP HTTP request: every request
	// carries the kretto token of its caller instead of the configured one
	ForwardToken bool
	// ToolProfiles maps a kretto API client name (the Secret key suffix `bearer-token-<name>`) to
	// the tool exposure of its HTTP sessions; a client without a profile gets the global -tools
	// exposure. It needs token forwarding: the client name comes from the bearer token of the request
	ToolProfiles map[string]ToolsConfiguration
	// SessionTimeout closes an MCP HTTP session that has been idle for this long;  the timer restarts
	// after every request of the session
	SessionTimeout time.Duration
	// Stateless serves the MCP HTTP endpoint without sessions: no Mcp-Session-Id is issued or
	// required, every request is self-contained
	Stateless bool
	// TrustedProxies lists the networks whose X-Forwarded-For / X-Real-IP headers carry the client
	// address: the address of the rate limiter and the logs is taken from the headers only when the
	// peer belongs to one of them; an empty list ignores the headers
	TrustedProxies []netip.Prefix
	// TLSCert is the PEM file with the server certificate of the MCP HTTPS endpoint
	TLSCert string
	// TLSKey is the PEM file with the private key of the MCP HTTPS endpoint certificate
	TLSKey string
}

// TracingConfiguration holds the OpenTelemetry tracing settings
type TracingConfiguration struct {
	// Protocol is the exporter protocol: http (OTLP over HTTP) or stdout (spans to stderr)
	Protocol string
	// Endpoint is the OTLP collector address (host:port or a URL); an empty value disables tracing
	Endpoint string
	// Insecure sends spans over plain HTTP
	Insecure bool
	// Sampler is the OTEL_TRACES_SAMPLER name: always_on, always_off, traceidratio or parentbased_traceidratio
	Sampler string
	// SamplerArg is the ratio of the ratio samplers (0..1)
	SamplerArg float64
	// CertificateFile is the PEM file with the CA certificates the OTLP collector is verified against
	CertificateFile string
	// ClientCertificateFile is the PEM file with the client certificate of the OTLP mTLS
	ClientCertificateFile string
	// ClientKeyFile is the PEM file with the private key of the OTLP mTLS client certificate
	ClientKeyFile string
}

// MetricsConfiguration holds the Prometheus metrics endpoint settings
type MetricsConfiguration struct {
	// Addr is the listen address of a separate /metrics endpoint in the host:port form
	Addr string
}

// Configuration holds all kretto-mcp settings
type Configuration struct {
	Kretto KrettoConfiguration

	Log LogConfiguration

	Tools ToolsConfiguration

	HTTP HTTPConfiguration

	Tracing TracingConfiguration

	Metrics MetricsConfiguration

	// toolsRaw is the unparsed -tools value until validate normalizes it into Tools
	toolsRaw string

	// toolProfilesRaw is the unparsed -http-tool-profiles value until validate normalizes it
	toolProfilesRaw string

	// sessionTimeoutRaw is the unparsed -http-session-timeout value until validate parses it
	sessionTimeoutRaw string

	// trustedProxiesRaw is the unparsed -http-trusted-proxies value until validate parses it
	trustedProxiesRaw string

	useEnvFile bool

	// TLSReloadInterval is how often the TLS material files (the OTLP CA and the client certificate) are checked for changes
	TLSReloadInterval time.Duration

	// tlsReloadIntervalRaw is the unparsed -tls-reload-interval value until validate parses it
	tlsReloadIntervalRaw string

	// flagsSet is the map of the flags that were set explicitly
	flagsSet map[string]bool
}

// Config is the global configuration instance
var Config *Configuration

// InitConfig initializes the global configuration from the given command-line arguments
func InitConfig(args []string) error {
	var err error

	Config, err = loadConfig(args)
	if err != nil {
		return fmt.Errorf("config init: %w", err)
	}

	return nil
}

func loadConfig(args []string) (*Configuration, error) {
	cfg := &Configuration{
		flagsSet: make(map[string]bool),
	}

	// Register the flags with their defaults
	flagSet := cfg.initFlags()

	// Parse the command-line flags
	if err := flagSet.Parse(args); err != nil {
		if err == flag.ErrHelp {
			os.Exit(0)
		}

		return nil, fmt.Errorf("parse flags: %w", err)
	}

	if flagSet.NArg() > 0 {
		return nil, fmt.Errorf("unexpected arguments: %v", flagSet.Args())
	}

	// Remember which flags were set explicitly
	flagSet.Visit(cfg.markFlagAsSet)

	// Load env from a file
	if cfg.useEnvFile {
		if err := cfg.loadFromEnvFile(); err != nil {
			return nil, fmt.Errorf("error load from env-file: %w", err)
		}
	}

	// Fill the values from the environment
	if err := cfg.loadFromEnv(); err != nil {
		return nil, fmt.Errorf("error load from env: %w", err)
	}

	// Validate the values
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("validation: %w", err)
	}

	return cfg, nil
}

func (cfg *Configuration) initFlags() *flag.FlagSet {
	flagSet := flag.NewFlagSet("kretto-mcp", flag.ContinueOnError)

	flagSet.BoolVar(&cfg.useEnvFile, "use-env-file", false, "Use env file")

	flagSet.StringVar(&cfg.Kretto.URL, "kretto-url", DefaultKrettoURL, "Base URL of the kretto HTTP API")

	flagSet.StringVar(&cfg.Log.Level, "log-level", DefaultLogLevel, "Log level")
	flagSet.StringVar(&cfg.Log.Encoding, "log-encoding", DefaultLogEncoding, "Log encoding")

	flagSet.StringVar(&cfg.toolsRaw, "tools", DefaultTools, "Comma-separated tool contours to expose: jobs, executions, cronjobs, actions the \":write\" suffix adds the write tools of that contour (\"all\" means every contour)")

	flagSet.StringVar(&cfg.HTTP.Addr, "http-addr", "", "Listen address of the MCP Streamable HTTP transport in the host:port form (empty: stdio)")
	flagSet.StringVar(&cfg.HTTP.AuthToken, "http-auth-token", "", "Bearer token the MCP HTTP clients must present; mutually exclusive with -http-forward-token")
	flagSet.BoolVar(&cfg.HTTP.ForwardToken, "http-forward-token", false, "Call kretto with the bearer token of the MCP HTTP request instead of the KRETTO_TOKEN environment")
	flagSet.StringVar(&cfg.toolProfilesRaw, "http-tool-profiles", "", "Tool exposure per kretto API client for HTTP token forwarding: name=contours separated by \";\" (for example \"mcp-ro=all;mcp-rw=all:write\"); the name is the bearer-token-<name> Secret key suffix")
	flagSet.StringVar(&cfg.sessionTimeoutRaw, "http-session-timeout", DefaultHTTPSessionTimeout, "Idle timeout of an MCP HTTP session as a Go duration (for example 30m); an idle session is closed and its id stops working")
	flagSet.StringVar(&cfg.trustedProxiesRaw, "http-trusted-proxies", "", "Comma-separated CIDRs of reverse proxies whose X-Forwarded-For / X-Real-IP headers carry the client address")
	flagSet.StringVar(&cfg.HTTP.TLSCert, "http-tls-cert", "", "PEM file with the server certificate of the MCP HTTPS endpoint; requires -http-tls-key")
	flagSet.StringVar(&cfg.HTTP.TLSKey, "http-tls-key", "", "PEM file with the private key of the MCP HTTPS endpoint certificate; requires -http-tls-cert")
	flagSet.BoolVar(&cfg.HTTP.Stateless, "http-stateless", false, "Serve MCP HTTP without sessions: no Mcp-Session-Id is issued or required, GET/DELETE answer 405; for multiple replicas behind any load balancer")

	flagSet.StringVar(&cfg.Tracing.Protocol, "otlp-protocol", TracingProtocolHTTP, "OTLP collector protocol: http (OTLP over HTTP) or stdout (spans to stderr)")
	flagSet.StringVar(&cfg.Tracing.Endpoint, "otlp-endpoint", "", "OTLP collector endpoint (host:port or a URL); an empty value keeps tracing disabled")
	flagSet.BoolVar(&cfg.Tracing.Insecure, "otlp-insecure", false, "Send spans over plain HTTP to the OTLP collector")
	flagSet.StringVar(&cfg.Tracing.Sampler, "otlp-sampler-type", DefaultTracingSampler, "Tracing sampler: always_on, always_off, traceidratio or parentbased_traceidratio")
	flagSet.Float64Var(&cfg.Tracing.SamplerArg, "otlp-sampler-ratio", DefaultTracingSamplerArg, "Ratio of the traceidratio / parentbased_traceidratio sampler (0..1)")
	flagSet.StringVar(&cfg.Tracing.CertificateFile, "otlp-certificate", "", "PEM file with the CA certificates to verify the OTLP collector (empty: system roots)")
	flagSet.StringVar(&cfg.Tracing.ClientCertificateFile, "otlp-client-certificate", "", "PEM file with the client certificate of the OTLP mTLS")
	flagSet.StringVar(&cfg.Tracing.ClientKeyFile, "otlp-client-key", "", "PEM file with the private key of the OTLP mTLS client certificate")

	flagSet.StringVar(&cfg.Metrics.Addr, "metrics-addr", "", "Listen address of a separate /metrics endpoint in the host:port form (empty: the metrics are not served)")

	flagSet.StringVar(&cfg.tlsReloadIntervalRaw, "tls-reload-interval", DefaultTLSReloadInterval, "Period the TLS material files (OTLP CA and client certificate) are checked for changes")

	configExtension.RegisterFlags(flagSet, cfg)

	return flagSet
}

func (cfg *Configuration) loadFromEnv() error {
	if !cfg.isFlagSet("kretto-url") {
		val, err := getEnvString("KRETTO_URL", DefaultKrettoURL)
		if err != nil {
			return fmt.Errorf("invalid KRETTO_URL: %w", err)
		}
		cfg.Kretto.URL = val
	}

	val, err := getEnvString("KRETTO_TOKEN", "")
	if err != nil {
		return fmt.Errorf("invalid KRETTO_TOKEN: %w", err)
	}
	cfg.Kretto.Token = val

	if !cfg.isFlagSet("log-level") {
		val, err := getEnvString("LOG_LEVEL", DefaultLogLevel)
		if err != nil {
			return fmt.Errorf("invalid LOG_LEVEL: %w", err)
		}
		cfg.Log.Level = val
	}

	if !cfg.isFlagSet("log-encoding") {
		val, err := getEnvString("LOG_ENCODING", DefaultLogEncoding)
		if err != nil {
			return fmt.Errorf("invalid LOG_ENCODING: %w", err)
		}
		cfg.Log.Encoding = val
	}

	if !cfg.isFlagSet("tools") {
		val, err := getEnvString("TOOLS", DefaultTools)
		if err != nil {
			return fmt.Errorf("invalid TOOLS: %w", err)
		}
		cfg.toolsRaw = val
	}

	if !cfg.isFlagSet("http-addr") {
		val, err := getEnvString("HTTP_ADDR", "")
		if err != nil {
			return fmt.Errorf("invalid HTTP_ADDR: %w", err)
		}
		cfg.HTTP.Addr = val
	}

	if !cfg.isFlagSet("http-auth-token") {
		val, err := getEnvString("HTTP_AUTH_TOKEN", "")
		if err != nil {
			return fmt.Errorf("invalid HTTP_AUTH_TOKEN: %w", err)
		}
		cfg.HTTP.AuthToken = val
	}

	if !cfg.isFlagSet("http-forward-token") {
		val, err := getEnvBool("HTTP_FORWARD_TOKEN", false)
		if err != nil {
			return fmt.Errorf("invalid HTTP_FORWARD_TOKEN: %w", err)
		}
		cfg.HTTP.ForwardToken = val
	}

	if !cfg.isFlagSet("http-tool-profiles") {
		val, err := getEnvString("HTTP_TOOL_PROFILES", "")
		if err != nil {
			return fmt.Errorf("invalid HTTP_TOOL_PROFILES: %w", err)
		}
		cfg.toolProfilesRaw = val
	}

	if !cfg.isFlagSet("http-session-timeout") {
		val, err := getEnvString("HTTP_SESSION_TIMEOUT", DefaultHTTPSessionTimeout)
		if err != nil {
			return fmt.Errorf("invalid HTTP_SESSION_TIMEOUT: %w", err)
		}
		cfg.sessionTimeoutRaw = val
	}

	if !cfg.isFlagSet("http-trusted-proxies") {
		val, err := getEnvString("HTTP_TRUSTED_PROXIES", "")
		if err != nil {
			return fmt.Errorf("invalid HTTP_TRUSTED_PROXIES: %w", err)
		}
		cfg.trustedProxiesRaw = val
	}

	if !cfg.isFlagSet("http-tls-cert") {
		val, err := getEnvString("HTTP_TLS_CERT", "")
		if err != nil {
			return fmt.Errorf("invalid HTTP_TLS_CERT: %w", err)
		}
		cfg.HTTP.TLSCert = val
	}

	if !cfg.isFlagSet("http-tls-key") {
		val, err := getEnvString("HTTP_TLS_KEY", "")
		if err != nil {
			return fmt.Errorf("invalid HTTP_TLS_KEY: %w", err)
		}
		cfg.HTTP.TLSKey = val
	}

	if !cfg.isFlagSet("http-stateless") {
		val, err := getEnvBool("HTTP_STATELESS", false)
		if err != nil {
			return fmt.Errorf("invalid HTTP_STATELESS: %w", err)
		}
		cfg.HTTP.Stateless = val
	}

	if !cfg.isFlagSet("otlp-protocol") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_PROTOCOL", TracingProtocolHTTP)
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_PROTOCOL: %w", err)
		}
		cfg.Tracing.Protocol = val
	}

	if !cfg.isFlagSet("otlp-endpoint") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_ENDPOINT: %w", err)
		}
		cfg.Tracing.Endpoint = val
	}

	if !cfg.isFlagSet("otlp-sampler-type") {
		val, err := getEnvString("OTEL_TRACES_SAMPLER", DefaultTracingSampler)
		if err != nil {
			return fmt.Errorf("invalid OTEL_TRACES_SAMPLER: %w", err)
		}
		cfg.Tracing.Sampler = val
	}

	if !cfg.isFlagSet("otlp-insecure") {
		val, err := getEnvBool("OTEL_EXPORTER_OTLP_INSECURE", false)
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_INSECURE: %w", err)
		}
		cfg.Tracing.Insecure = val
	}

	if !cfg.isFlagSet("otlp-sampler-ratio") {
		val, err := getEnvFloat64("OTEL_TRACES_SAMPLER_ARG", DefaultTracingSamplerArg)
		if err != nil {
			return fmt.Errorf("invalid OTEL_TRACES_SAMPLER_ARG: %w", err)
		}
		cfg.Tracing.SamplerArg = val
	}

	if !cfg.isFlagSet("otlp-certificate") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_CERTIFICATE", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_CERTIFICATE: %w", err)
		}
		cfg.Tracing.CertificateFile = val
	}

	if !cfg.isFlagSet("otlp-client-certificate") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE: %w", err)
		}
		cfg.Tracing.ClientCertificateFile = val
	}

	if !cfg.isFlagSet("otlp-client-key") {
		val, err := getEnvString("OTEL_EXPORTER_OTLP_CLIENT_KEY", "")
		if err != nil {
			return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_CLIENT_KEY: %w", err)
		}
		cfg.Tracing.ClientKeyFile = val
	}

	if !cfg.isFlagSet("metrics-addr") {
		val, err := getEnvString("METRICS_ADDR", "")
		if err != nil {
			return fmt.Errorf("invalid METRICS_ADDR: %w", err)
		}
		cfg.Metrics.Addr = val
	}

	if !cfg.isFlagSet("tls-reload-interval") {
		val, err := getEnvString("TLS_RELOAD_INTERVAL", DefaultTLSReloadInterval)
		if err != nil {
			return fmt.Errorf("invalid TLS_RELOAD_INTERVAL: %w", err)
		}
		cfg.tlsReloadIntervalRaw = val
	}

	if err := configExtension.LoadEnv(cfg); err != nil {
		return err
	}

	return nil
}

// validate checks the configuration values and normalizes their case
func (cfg *Configuration) validate() error {
	if strings.TrimSpace(cfg.Kretto.URL) == "" {
		return fmt.Errorf("kretto url is required")
	}

	if _, err := url.ParseRequestURI(cfg.Kretto.URL); err != nil {
		return fmt.Errorf("invalid kretto url %q: %w", cfg.Kretto.URL, err)
	}

	validLogLevels := []string{"debug", "info", "warn", "warning", "error"}
	cfg.Log.Level = strings.ToLower(cfg.Log.Level)
	if !slices.Contains(validLogLevels, cfg.Log.Level) {
		return fmt.Errorf("invalid log level: %s", cfg.Log.Level)
	}

	validEncodings := []string{"console", "json"}
	cfg.Log.Encoding = strings.ToLower(cfg.Log.Encoding)
	if !slices.Contains(validEncodings, cfg.Log.Encoding) {
		return fmt.Errorf("invalid encoding: %s", cfg.Log.Encoding)
	}

	tools, err := parseTools(cfg.toolsRaw)
	if err != nil {
		return err
	}
	cfg.Tools = tools

	profiles, err := parseToolProfiles(cfg.toolProfilesRaw)
	if err != nil {
		return err
	}
	cfg.HTTP.ToolProfiles = profiles

	sessionTimeout, err := parseSessionTimeout(cfg.sessionTimeoutRaw)
	if err != nil {
		return err
	}
	cfg.HTTP.SessionTimeout = sessionTimeout

	trustedProxies, err := parseTrustedProxies(cfg.trustedProxiesRaw)
	if err != nil {
		return err
	}
	cfg.HTTP.TrustedProxies = trustedProxies

	tlsReloadInterval, err := parseTLSReloadInterval(cfg.tlsReloadIntervalRaw)
	if err != nil {
		return err
	}
	cfg.TLSReloadInterval = tlsReloadInterval

	if err := validateHTTP(cfg.HTTP); err != nil {
		return err
	}

	if err := validateTracing(cfg.Tracing); err != nil {
		return err
	}

	if err := validateMetrics(cfg.Metrics); err != nil {
		return err
	}

	if cfg.HTTP.ForwardToken && cfg.Kretto.Token != "" {
		return fmt.Errorf("http-forward-token and env KRETTO_TOKEN are mutually exclusive: the kretto token comes from the MCP HTTP request")
	}

	if err := configExtension.Validate(cfg); err != nil {
		return err
	}

	return nil
}

// validateHTTP checks the transport settings
func validateHTTP(httpCfg HTTPConfiguration) error {
	if len(httpCfg.ToolProfiles) > 0 && httpCfg.Addr == "" {
		return fmt.Errorf("http-tool-profiles requires http-addr")
	}

	if (httpCfg.TLSCert == "") != (httpCfg.TLSKey == "") {
		return fmt.Errorf("http-tls-cert and http-tls-key must be set together")
	}

	if httpCfg.Addr == "" {
		if httpCfg.AuthToken != "" {
			return fmt.Errorf("http-auth-token requires http-addr")
		}

		if httpCfg.ForwardToken {
			return fmt.Errorf("http-forward-token requires http-addr")
		}

		if httpCfg.TLSCert != "" {
			return fmt.Errorf("http-tls-cert requires http-addr")
		}

		if httpCfg.Stateless {
			return fmt.Errorf("http-stateless requires http-addr")
		}

		return nil
	}

	if _, _, err := net.SplitHostPort(httpCfg.Addr); err != nil {
		return fmt.Errorf("invalid http-addr %q: %w", httpCfg.Addr, err)
	}

	if httpCfg.AuthToken != "" && httpCfg.ForwardToken {
		return fmt.Errorf("http-auth-token and http-forward-token are mutually exclusive")
	}

	if len(httpCfg.ToolProfiles) > 0 && !httpCfg.ForwardToken {
		return fmt.Errorf("http-tool-profiles requires http-forward-token")
	}

	if !isLoopbackAddr(httpCfg.Addr) && httpCfg.AuthToken == "" && !httpCfg.ForwardToken && !configExtension.AuthConfigured(httpCfg) {
		return fmt.Errorf("http-addr %q is not a loopback address: set http-auth-token or http-forward-token", httpCfg.Addr)
	}

	return nil
}

// validateTracing checks the tracing settings
func validateTracing(tracing TracingConfiguration) error {
	if !slices.Contains([]string{TracingProtocolHTTP, TracingProtocolStdout}, tracing.Protocol) {
		return fmt.Errorf("invalid OTEL_EXPORTER_OTLP_PROTOCOL %q: use %s or %s", tracing.Protocol, TracingProtocolHTTP, TracingProtocolStdout)
	}

	validSamplers := []string{"always_on", "always_off", "traceidratio", "parentbased_traceidratio"}
	if !slices.Contains(validSamplers, tracing.Sampler) {
		return fmt.Errorf("invalid OTEL_TRACES_SAMPLER %q: use one of %s", tracing.Sampler, strings.Join(validSamplers, ", "))
	}

	if tracing.Sampler != "always_on" && tracing.Sampler != "always_off" && (tracing.SamplerArg < 0 || tracing.SamplerArg > 1) {
		return fmt.Errorf("invalid OTEL_TRACES_SAMPLER_ARG %v: the ratio must be between 0 and 1", tracing.SamplerArg)
	}

	if (tracing.ClientCertificateFile == "") != (tracing.ClientKeyFile == "") {
		return fmt.Errorf("otlp-client-certificate and otlp-client-key must be together")
	}

	return nil
}

// validateMetrics checks the metrics endpoint address
func validateMetrics(metrics MetricsConfiguration) error {
	if metrics.Addr == "" {
		return nil
	}

	if _, _, err := net.SplitHostPort(metrics.Addr); err != nil {
		return fmt.Errorf("invalid metrics-addr %q: %w", metrics.Addr, err)
	}

	return nil
}

// isLoopbackAddr reports whether the listen address accepts connections from the local host only
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}

	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

func (cfg *Configuration) markFlagAsSet(f *flag.Flag) {
	cfg.flagsSet[f.Name] = true
}

func (cfg *Configuration) isFlagSet(name string) bool {
	return cfg.flagsSet[name]
}

// InsecureURL reports that the kretto API is called over plain HTTP to a non-loopback host
func (c KrettoConfiguration) InsecureURL() bool {
	parsed, err := url.Parse(c.URL)
	if err != nil || parsed.Scheme != "http" {
		return false
	}

	host := parsed.Hostname()
	if host == "localhost" {
		return false
	}

	ip := net.ParseIP(host)

	return ip == nil || !ip.IsLoopback()
}

// PlainHTTPOnPublicAddr reports that the MCP HTTP endpoint is served over plain HTTP on a
// non-loopback address
func (c HTTPConfiguration) PlainHTTPOnPublicAddr() bool {
	return c.Addr != "" && c.TLSCert == "" && !isLoopbackAddr(c.Addr)
}

// AllContours returns every tool contour in registration order
func AllContours() []string {
	return []string{ContourJobs, ContourExecutions, ContourCronJobs, ContourActions}
}

// parseTools normalizes the TOOLS value into the exposure configuration
func parseTools(raw string) (ToolsConfiguration, error) {
	enabled := make(map[string]bool)
	writable := make(map[string]bool)

	for _, token := range strings.Split(raw, ",") {
		token := strings.ToLower(strings.TrimSpace(token))
		if token == "" {
			continue
		}

		contour, wantWrite := strings.CutSuffix(token, contourWriteSuffix)
		if contour == "" {
			return ToolsConfiguration{}, fmt.Errorf("invalid TOOLS %q: empty contour before %s", raw, contourWriteSuffix)
		}

		contours, err := expandContour(contour, raw)
		if err != nil {
			return ToolsConfiguration{}, err
		}

		for _, c := range contours {
			enabled[c] = true
			if wantWrite {
				writable[c] = true
			}
		}
	}

	if len(enabled) == 0 {
		return ToolsConfiguration{}, fmt.Errorf("invalid TOOLS %q: empty contour list", raw)
	}

	config := ToolsConfiguration{}
	for _, c := range AllContours() {
		if enabled[c] {
			config.Contours = append(config.Contours, c)
		}

		if writable[c] {
			config.Write = append(config.Write, c)
		}
	}

	return config, nil
}

// parseToolProfiles parses the HTTP_TOOL_PROFILES value
func parseToolProfiles(raw string) (map[string]ToolsConfiguration, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}

	profiles := make(map[string]ToolsConfiguration)

	for _, token := range strings.Split(raw, ";") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}

		name, exposure, ok := strings.Cut(token, "=")
		if !ok {
			return nil, fmt.Errorf("invalid HTTP_TOOL_PROFILES %q: profile %q has no \"=\"", raw, token)
		}

		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("invalid HTTP_TOOL_PROFILES %q: profile %q has an empty name", raw, token)
		}

		if _, exists := profiles[name]; exists {
			return nil, fmt.Errorf("invalid HTTP_TOOL_PROFILES %q: duplicate profile name %q", raw, name)
		}

		tools, err := parseTools(exposure)
		if err != nil {
			return nil, fmt.Errorf("invalid HTTP_TOOL_PROFILES %q: profile %q: %w", raw, name, err)
		}

		profiles[name] = tools
	}

	if len(profiles) == 0 {
		return nil, fmt.Errorf("invalid HTTP_TOOL_PROFILES %q: empty profile list", raw)
	}

	return profiles, nil
}

// parseSessionTimeout parses the HTTP_SESSION_TIMEOUT value: a positive Go duration
func parseSessionTimeout(raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("invalid HTTP_SESSION_TIMEOUT: empty value")
	}

	timeout, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid HTTP_SESSION_TIMEOUT %q: %w", raw, err)
	}

	if timeout <= 0 {
		return 0, fmt.Errorf("invalid HTTP_SESSION_TIMEOUT %q: must be positive", raw)
	}

	return timeout, nil
}

// parseTrustedProxies parses the HTTP_TRUSTED_PROXIES value: comma-separated CIDRs
func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix

	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("invalid HTTP_TRUSTED_PROXIES %q: %w", raw, err)
		}

		prefixes = append(prefixes, prefix)
	}

	return prefixes, nil
}

// parseTLSReloadInterval parses the TLS material check period: it must be a positive Go duration
func parseTLSReloadInterval(raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("invalid TLS_RELOAD_INTERVAL: empty value")
	}

	interval, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid TLS_RELOAD_INTERVAL %q: %w", raw, err)
	}

	if interval <= 0 {
		return 0, fmt.Errorf("invalid TLS_RELOAD_INTERVAL %q: must be positive", raw)
	}

	return interval, nil
}

// expandContour resolves one contour token: a known name or the "all" alias
func expandContour(contour, raw string) ([]string, error) {
	if contour == contourAll {
		return AllContours(), nil
	}

	if slices.Contains(AllContours(), contour) {
		return []string{contour}, nil
	}

	return nil, fmt.Errorf("invalid TOOLS %q: unknown contour %q (valid: %s, %s)", raw, contour, strings.Join(AllContours(), ", "), contourAll)
}

// Enabled reports whether tracing is configured
func (c TracingConfiguration) Enabled() bool {
	return c.Endpoint != "" || c.Protocol == TracingProtocolStdout
}
