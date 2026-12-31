package conf

import (
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// clearConfigEnv removes the environment variables the configuration reads and restores them after
// the test, so a shell or a CI runner cannot leak values into the test.
func clearConfigEnv(t *testing.T) {
	t.Helper()

	for _, key := range []string{"KRETTO_URL", "KRETTO_TOKEN", "LOG_LEVEL", "LOG_ENCODING", "TOOLS", "HTTP_ADDR", "HTTP_AUTH_TOKEN", "HTTP_FORWARD_TOKEN", "HTTP_TOOL_PROFILES", "HTTP_SESSION_TIMEOUT", "HTTP_TRUSTED_PROXIES", "HTTP_TLS_CERT", "HTTP_TLS_KEY", "HTTP_STATELESS", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_INSECURE", "OTEL_TRACES_SAMPLER", "OTEL_TRACES_SAMPLER_ARG", "OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_CLIENT_KEY", "TLS_RELOAD_INTERVAL", "METRICS_ADDR"} {
		old, ok := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

// TestInitConfig_Defaults checks that with no flags and no environment variables the configuration
// falls back to the built-in defaults: the local kretto URL, the info log level and JSON encoding.
func TestInitConfig_Defaults(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if Config.Kretto.URL != DefaultKrettoURL {
		t.Errorf("Kretto.URL = %q, want %q", Config.Kretto.URL, DefaultKrettoURL)
	}
	if Config.Kretto.Token != "" {
		t.Errorf("Kretto.Token = %q, want empty", Config.Kretto.Token)
	}
	if Config.Log.Level != "info" {
		t.Errorf("Log.Level = %q, want %q", Config.Log.Level, "info")
	}
	if Config.Log.Encoding != "json" {
		t.Errorf("Log.Encoding = %q, want %q", Config.Log.Encoding, "json")
	}
}

// TestInitConfig_TracingDefaults checks that tracing is off by default: the protocol takes the
// kretto default http, the sampler is always_on (the MCP server values every root trace), and an
// empty endpoint keeps the exporter unconfigured.
func TestInitConfig_TracingDefaults(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if Config.Tracing.Enabled() {
		t.Errorf("Tracing.Enabled() = true, want false without OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	if Config.Tracing.Protocol != TracingProtocolHTTP {
		t.Errorf("Tracing.Protocol = %q, want %q", Config.Tracing.Protocol, TracingProtocolHTTP)
	}
	if Config.Tracing.Sampler != DefaultTracingSampler {
		t.Errorf("Tracing.Sampler = %q, want %q", Config.Tracing.Sampler, DefaultTracingSampler)
	}
	if Config.Tracing.SamplerArg != DefaultTracingSamplerArg {
		t.Errorf("Tracing.SamplerArg = %v, want %v", Config.Tracing.SamplerArg, DefaultTracingSamplerArg)
	}
}

// TestInitConfig_TracingEnv checks that the OTEL_* environment variables configure the exporter the
// same way they configure the kretto server, that the sampler ratio is read as a float, and that
// the stdout protocol enables tracing without an endpoint.
func TestInitConfig_TracingEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_traceidratio")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.25")

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if !Config.Tracing.Enabled() {
		t.Errorf("Tracing.Enabled() = false, want true with OTEL_EXPORTER_OTLP_ENDPOINT set")
	}
	if Config.Tracing.Endpoint != "collector:4318" {
		t.Errorf("Tracing.Endpoint = %q, want collector:4318", Config.Tracing.Endpoint)
	}
	if !Config.Tracing.Insecure {
		t.Errorf("Tracing.Insecure = false, want true")
	}
	if Config.Tracing.Sampler != "parentbased_traceidratio" {
		t.Errorf("Tracing.Sampler = %q, want parentbased_traceidratio", Config.Tracing.Sampler)
	}
	if Config.Tracing.SamplerArg != 0.25 {
		t.Errorf("Tracing.SamplerArg = %v, want 0.25", Config.Tracing.SamplerArg)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", TracingProtocolStdout)
	t.Setenv("OTEL_TRACES_SAMPLER", DefaultTracingSampler)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig with stdout: %v", err)
	}
	if !Config.Tracing.Enabled() {
		t.Errorf("Tracing.Enabled() = false, want true for the stdout protocol without an endpoint")
	}
}

// TestInitConfig_TracingValidation checks that an unknown protocol, an unknown sampler, a sampler
// ratio outside 0..1 or a broken insecure flag is rejected at startup instead of silently
// disabling the spans.
func TestInitConfig_TracingValidation(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "unsupported protocol",
			env:     map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"},
			wantErr: "OTEL_EXPORTER_OTLP_PROTOCOL",
		},
		{
			name:    "unsupported sampler",
			env:     map[string]string{"OTEL_TRACES_SAMPLER": "sometimes"},
			wantErr: "OTEL_TRACES_SAMPLER",
		},
		{
			name:    "ratio above one",
			env:     map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "1.5"},
			wantErr: "OTEL_TRACES_SAMPLER_ARG",
		},
		{
			name:    "invalid insecure flag",
			env:     map[string]string{"OTEL_EXPORTER_OTLP_INSECURE": "maybe"},
			wantErr: "OTEL_EXPORTER_OTLP_INSECURE",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			err := InitConfig(nil)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestInitConfig_TracingFlags checks the -otlp-* flags: they configure tracing without any
// environment, take precedence over the OTEL_* variables (flag over env, like the other settings),
// and the unrelated -http-* flags do not affect the tracing settings: the env guards of tracing
// must watch their own flags only
func TestInitConfig_TracingFlags(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig([]string{"-otlp-endpoint", "flag-collector:4318"}); err != nil {
		t.Fatalf("InitConfig with flags only: %v", err)
	}
	if !Config.Tracing.Enabled() {
		t.Errorf("Tracing.Enabled() = false, want true with -otlp-endpoint set")
	}
	if Config.Tracing.Endpoint != "flag-collector:4318" {
		t.Errorf("Tracing.Endpoint = %q, want the flag value", Config.Tracing.Endpoint)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "env-collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", TracingProtocolStdout)
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "false")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.1")

	err := InitConfig([]string{
		"-otlp-endpoint", "flag-collector:4318",
		"-otlp-protocol", TracingProtocolHTTP,
		"-otlp-insecure",
		"-otlp-sampler-type", "parentbased_traceidratio",
		"-otlp-sampler-ratio", "0.75",
	})
	if err != nil {
		t.Fatalf("InitConfig with flags and env: %v", err)
	}

	if Config.Tracing.Endpoint != "flag-collector:4318" {
		t.Errorf("Tracing.Endpoint = %q, want the flag value over the env", Config.Tracing.Endpoint)
	}
	if Config.Tracing.Protocol != TracingProtocolHTTP {
		t.Errorf("Tracing.Protocol = %q, want the flag value over the env", Config.Tracing.Protocol)
	}
	if !Config.Tracing.Insecure {
		t.Errorf("Tracing.Insecure = false, want the flag value true over the env")
	}
	if Config.Tracing.Sampler != "parentbased_traceidratio" {
		t.Errorf("Tracing.Sampler = %q, want the flag value over the env", Config.Tracing.Sampler)
	}
	if Config.Tracing.SamplerArg != 0.75 {
		t.Errorf("Tracing.SamplerArg = %v, want the flag value 0.75 over the env", Config.Tracing.SamplerArg)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "env-collector:4318")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.25")
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")

	if err := InitConfig([]string{"-http-addr", "127.0.0.1:8081", "-http-forward-token"}); err != nil {
		t.Fatalf("InitConfig with -http-* flags: %v", err)
	}
	if Config.Tracing.Endpoint != "env-collector:4318" {
		t.Errorf("Tracing.Endpoint = %q, want the env value: the -http-* flags must not stop the tracing env", Config.Tracing.Endpoint)
	}
	if Config.Tracing.SamplerArg != 0.25 || !Config.Tracing.Insecure {
		t.Errorf("Tracing.SamplerArg = %v, Insecure = %v, want 0.25 and true from the env", Config.Tracing.SamplerArg, Config.Tracing.Insecure)
	}
}

// TestInitConfig_TracingTLS checks the OTLP TLS settings: the defaults (no certificate files and
// the one minute reload period), the -otlp-* and -tls-reload-interval flags, and the OTEL_* env
// variables
func TestInitConfig_TracingTLS(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}
	if Config.Tracing.CertificateFile != "" || Config.Tracing.ClientCertificateFile != "" || Config.Tracing.ClientKeyFile != "" {
		t.Errorf("Tracing certificate files = %q/%q/%q, want empty by default",
			Config.Tracing.CertificateFile, Config.Tracing.ClientCertificateFile, Config.Tracing.ClientKeyFile)
	}
	if Config.TLSReloadInterval != time.Minute {
		t.Errorf("TLSReloadInterval = %s, want 1m", Config.TLSReloadInterval)
	}

	err := InitConfig([]string{
		"-otlp-certificate", "/ca.pem",
		"-otlp-client-certificate", "/client.pem",
		"-otlp-client-key", "/client.key",
		"-tls-reload-interval", "15s",
	})
	if err != nil {
		t.Fatalf("InitConfig with flags: %v", err)
	}
	if Config.Tracing.CertificateFile != "/ca.pem" || Config.Tracing.ClientCertificateFile != "/client.pem" || Config.Tracing.ClientKeyFile != "/client.key" {
		t.Errorf("Tracing certificate files = %q/%q/%q, want the flag values",
			Config.Tracing.CertificateFile, Config.Tracing.ClientCertificateFile, Config.Tracing.ClientKeyFile)
	}
	if Config.TLSReloadInterval != 15*time.Second {
		t.Errorf("TLSReloadInterval = %s, want 15s", Config.TLSReloadInterval)
	}

	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", "/env-ca.pem")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "/env-client.pem")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_KEY", "/env-client.key")
	t.Setenv("TLS_RELOAD_INTERVAL", "30s")

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig with env: %v", err)
	}
	if Config.Tracing.CertificateFile != "/env-ca.pem" || Config.Tracing.ClientCertificateFile != "/env-client.pem" || Config.Tracing.ClientKeyFile != "/env-client.key" {
		t.Errorf("Tracing certificate files = %q/%q/%q, want the env values",
			Config.Tracing.CertificateFile, Config.Tracing.ClientCertificateFile, Config.Tracing.ClientKeyFile)
	}
	if Config.TLSReloadInterval != 30*time.Second {
		t.Errorf("TLSReloadInterval = %s, want 30s", Config.TLSReloadInterval)
	}
}

// TestInitConfig_TracingTLSValidation checks the fail-fast validation: a client certificate without
// its key (and the other way round) and a non-positive or broken reload interval are rejected at
// startup
func TestInitConfig_TracingTLSValidation(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "certificate without key", args: []string{"-otlp-client-certificate", "/client.pem"}, wantErr: "otlp-client-certificate and otlp-client-key"},
		{name: "key without certificate", args: []string{"-otlp-client-key", "/client.key"}, wantErr: "otlp-client-certificate and otlp-client-key"},
		{name: "zero reload interval", args: []string{"-tls-reload-interval", "0s"}, wantErr: "must be positive"},
		{name: "broken reload interval", args: []string{"-tls-reload-interval", "soon"}, wantErr: "invalid TLS_RELOAD_INTERVAL"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)

			err := InitConfig(tc.args)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestInitConfig_MetricsAddr checks the metrics endpoint settings: the endpoint is off by default,
// the -metrics-addr flag and the METRICS_ADDR env turn it on, and a broken address fails the
// startup validation
func TestInitConfig_MetricsAddr(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}
	if Config.Metrics.Addr != "" {
		t.Errorf("Metrics.Addr = %q, want empty by default (the endpoint is off)", Config.Metrics.Addr)
	}

	if err := InitConfig([]string{"-metrics-addr", "127.0.0.1:9091"}); err != nil {
		t.Fatalf("InitConfig with the flag: %v", err)
	}
	if Config.Metrics.Addr != "127.0.0.1:9091" {
		t.Errorf("Metrics.Addr = %q, want the flag value", Config.Metrics.Addr)
	}

	t.Setenv("METRICS_ADDR", ":9091")

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig with the env: %v", err)
	}
	if Config.Metrics.Addr != ":9091" {
		t.Errorf("Metrics.Addr = %q, want the env value", Config.Metrics.Addr)
	}

	err := InitConfig([]string{"-metrics-addr", "no-port"})
	if err == nil {
		t.Fatalf("InitConfig with a broken address: expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "invalid metrics-addr") {
		t.Errorf("error = %q, want it to contain the address refusal", err.Error())
	}
}

// TestInitConfig_EnvOverridesDefaults checks that environment variables take precedence over the
// built-in defaults and that the log level and encoding are normalized to lower case.
func TestInitConfig_EnvOverridesDefaults(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("KRETTO_URL", "http://kretto.example:8080")
	t.Setenv("KRETTO_TOKEN", "sk-test")
	t.Setenv("LOG_LEVEL", "DEBUG")
	t.Setenv("LOG_ENCODING", "CONSOLE")

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if Config.Kretto.URL != "http://kretto.example:8080" {
		t.Errorf("Kretto.URL = %q, want %q", Config.Kretto.URL, "http://kretto.example:8080")
	}
	if Config.Kretto.Token != "sk-test" {
		t.Errorf("Kretto.Token = %q, want %q", Config.Kretto.Token, "sk-test")
	}
	if Config.Log.Level != "debug" {
		t.Errorf("Log.Level = %q, want %q", Config.Log.Level, "debug")
	}
	if Config.Log.Encoding != "console" {
		t.Errorf("Log.Encoding = %q, want %q", Config.Log.Encoding, "console")
	}
}

// TestInitConfig_FlagOverridesEnv checks the documented priority: an explicitly set flag wins over
// the environment variable, the same rule as in the main kretto service.
func TestInitConfig_FlagOverridesEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("KRETTO_URL", "http://env.example:8080")
	t.Setenv("LOG_LEVEL", "warn")

	if err := InitConfig([]string{"-kretto-url", "http://flag.example:8080", "-log-level", "debug"}); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if Config.Kretto.URL != "http://flag.example:8080" {
		t.Errorf("Kretto.URL = %q, want the flag value %q", Config.Kretto.URL, "http://flag.example:8080")
	}
	if Config.Log.Level != "debug" {
		t.Errorf("Log.Level = %q, want the flag value %q", Config.Log.Level, "debug")
	}
}

// TestInitConfig_Validation checks that invalid values are rejected at startup with a clear error
// instead of being silently accepted.
func TestInitConfig_Validation(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "invalid log level",
			args:    []string{"-log-level", "verbose"},
			wantErr: "invalid log level",
		},
		{
			name:    "invalid encoding",
			args:    []string{"-log-encoding", "yaml"},
			wantErr: "invalid encoding",
		},
		{
			name:    "invalid kretto url",
			args:    []string{"-kretto-url", "://bad"},
			wantErr: "invalid kretto url",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)

			err := InitConfig(tc.args)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestInitConfig_ToolsDefaults checks the tool exposure default: every contour is registered and
// no contour is opened for writing, so the server is read-only out of the box.
func TestInitConfig_ToolsDefaults(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if got, want := Config.Tools.Contours, AllContours(); !slices.Equal(got, want) {
		t.Errorf("Tools.Contours = %v, want %v", got, want)
	}
	if len(Config.Tools.Write) != 0 {
		t.Errorf("Tools.Write = %v, want empty by default", Config.Tools.Write)
	}
}

// TestInitConfig_ToolsEnv checks the TOOLS parsing: contour tokens select contours, the ":write"
// suffix opens the write tools of that contour only, and the result is normalized into the
// canonical contour order.
func TestInitConfig_ToolsEnv(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		wantContours []string
		wantWrite    []string
	}{
		{
			name:         "contours with a write suffix",
			raw:          " Jobs , jobs:write, cronjobs ",
			wantContours: []string{ContourJobs, ContourCronJobs},
			wantWrite:    []string{ContourJobs},
		},
		{
			name:         "all with write",
			raw:          "all:write",
			wantContours: AllContours(),
			wantWrite:    AllContours(),
		},
		{
			name:         "single read contour",
			raw:          "actions",
			wantContours: []string{ContourActions},
			wantWrite:    nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("TOOLS", tc.raw)

			if err := InitConfig(nil); err != nil {
				t.Fatalf("InitConfig: %v", err)
			}

			if !slices.Equal(Config.Tools.Contours, tc.wantContours) {
				t.Errorf("Tools.Contours = %v, want %v", Config.Tools.Contours, tc.wantContours)
			}
			if !slices.Equal(Config.Tools.Write, tc.wantWrite) {
				t.Errorf("Tools.Write = %v, want %v", Config.Tools.Write, tc.wantWrite)
			}
		})
	}
}

// TestInitConfig_ToolsFlagOverridesEnv checks the documented priority: an explicitly set -tools
// flag wins over the TOOLS environment variable.
func TestInitConfig_ToolsFlagOverridesEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("TOOLS", "actions")

	if err := InitConfig([]string{"-tools", "jobs:write"}); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if !slices.Equal(Config.Tools.Contours, []string{ContourJobs}) {
		t.Errorf("Tools.Contours = %v, want [%s]", Config.Tools.Contours, ContourJobs)
	}
	if !slices.Equal(Config.Tools.Write, []string{ContourJobs}) {
		t.Errorf("Tools.Write = %v, want [%s]", Config.Tools.Write, ContourJobs)
	}
}

// TestInitConfig_ToolsValidation checks that a malformed TOOLS value is rejected at startup with
// a clear error instead of silently exposing an unintended tool set.
func TestInitConfig_ToolsValidation(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{
			name:    "unknown contour",
			raw:     "jobs,foo",
			wantErr: "unknown contour",
		},
		{
			name:    "empty list",
			raw:     " , ",
			wantErr: "empty contour list",
		},
		{
			name:    "write suffix without a contour",
			raw:     ":write",
			wantErr: "empty contour before :write",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("TOOLS", tc.raw)

			err := InitConfig(nil)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestInitConfig_HTTPDefaults checks the transport default: no listen address means the stdio
// transport, and every HTTP option is off, so the HTTP settings cannot change a stdio run.
func TestInitConfig_HTTPDefaults(t *testing.T) {
	clearConfigEnv(t)

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if !reflect.DeepEqual(Config.HTTP, HTTPConfiguration{SessionTimeout: 30 * time.Minute}) {
		t.Errorf("HTTP = %+v, want the default session timeout and the stdio transport", Config.HTTP)
	}
}

// TestInitConfig_HTTPEnv checks the HTTP environment reading: the listen address, the endpoint
// gate token and the token forwarding switch come from the environment, and both credential
// modes pass the startup validation.
func TestInitConfig_HTTPEnv(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want HTTPConfiguration
	}{
		{
			name: "gate token on a loopback address",
			env:  map[string]string{"HTTP_ADDR": "127.0.0.1:8081", "HTTP_AUTH_TOKEN": "gate-secret"},
			want: HTTPConfiguration{Addr: "127.0.0.1:8081", AuthToken: "gate-secret", SessionTimeout: 30 * time.Minute},
		},
		{
			name: "token forwarding on a public address",
			env:  map[string]string{"HTTP_ADDR": ":8081", "HTTP_FORWARD_TOKEN": "true"},
			want: HTTPConfiguration{Addr: ":8081", ForwardToken: true, SessionTimeout: 30 * time.Minute},
		},
		{
			name: "session timeout from the environment",
			env:  map[string]string{"HTTP_ADDR": "127.0.0.1:8081", "HTTP_SESSION_TIMEOUT": "5m"},
			want: HTTPConfiguration{Addr: "127.0.0.1:8081", SessionTimeout: 5 * time.Minute},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			if err := InitConfig(nil); err != nil {
				t.Fatalf("InitConfig: %v", err)
			}

			if !reflect.DeepEqual(Config.HTTP, tc.want) {
				t.Errorf("HTTP = %+v, want %+v", Config.HTTP, tc.want)
			}
		})
	}
}

// TestInitConfig_HTTPTrustedProxies checks the trusted proxy list parsing: comma-separated CIDRs
// become prefixes, and a malformed CIDR is rejected at startup instead of being ignored.
func TestInitConfig_HTTPTrustedProxies(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("HTTP_TRUSTED_PROXIES", "10.0.0.0/8, 192.168.1.0/24")

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.168.1.0/24"),
	}
	if !reflect.DeepEqual(Config.HTTP.TrustedProxies, want) {
		t.Errorf("HTTP.TrustedProxies = %v, want %v", Config.HTTP.TrustedProxies, want)
	}

	clearConfigEnv(t)
	t.Setenv("HTTP_TRUSTED_PROXIES", "10.0.0.0/8,not-a-cidr")

	err := InitConfig(nil)
	if err == nil || !strings.Contains(err.Error(), "invalid HTTP_TRUSTED_PROXIES") {
		t.Errorf("InitConfig error = %v, want an invalid HTTP_TRUSTED_PROXIES error", err)
	}
}

// TestInitConfig_HTTPTLS checks the TLS settings of the MCP endpoint: the certificate and the key
// come from the flags or from HTTP_TLS_CERT / HTTP_TLS_KEY, and a flag wins over the environment,
// so the HTTPS mode is configured the same way as the rest of the transport.
func TestInitConfig_HTTPTLS(t *testing.T) {
	t.Run("flags", func(t *testing.T) {
		clearConfigEnv(t)

		err := InitConfig([]string{"-http-addr", ":8081", "-http-forward-token",
			"-http-tls-cert", "/certs/tls.crt", "-http-tls-key", "/certs/tls.key"})
		if err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if Config.HTTP.TLSCert != "/certs/tls.crt" || Config.HTTP.TLSKey != "/certs/tls.key" {
			t.Errorf("TLS = (%q, %q), want the flag values", Config.HTTP.TLSCert, Config.HTTP.TLSKey)
		}
	})

	t.Run("environment", func(t *testing.T) {
		clearConfigEnv(t)
		t.Setenv("HTTP_ADDR", "127.0.0.1:8081")
		t.Setenv("HTTP_TLS_CERT", "/env/tls.crt")
		t.Setenv("HTTP_TLS_KEY", "/env/tls.key")

		if err := InitConfig(nil); err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if Config.HTTP.TLSCert != "/env/tls.crt" || Config.HTTP.TLSKey != "/env/tls.key" {
			t.Errorf("TLS = (%q, %q), want the environment values", Config.HTTP.TLSCert, Config.HTTP.TLSKey)
		}
	})

	t.Run("flag overrides environment", func(t *testing.T) {
		clearConfigEnv(t)
		t.Setenv("HTTP_ADDR", "127.0.0.1:8081")
		t.Setenv("HTTP_TLS_CERT", "/env/tls.crt")
		t.Setenv("HTTP_TLS_KEY", "/env/tls.key")

		err := InitConfig([]string{"-http-tls-cert", "/flag/tls.crt", "-http-tls-key", "/flag/tls.key"})
		if err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if Config.HTTP.TLSCert != "/flag/tls.crt" || Config.HTTP.TLSKey != "/flag/tls.key" {
			t.Errorf("TLS = (%q, %q), want the flag values over the environment", Config.HTTP.TLSCert, Config.HTTP.TLSKey)
		}
	})
}

// TestInitConfig_HTTPTLSValidation checks the startup rules of the HTTPS mode: the certificate and
// the key are set together, TLS needs a listen address, and TLS does not replace the endpoint
// authentication — a public listener still needs a gate token or token forwarding.
func TestInitConfig_HTTPTLSValidation(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "certificate without a key",
			args:    []string{"-http-addr", "127.0.0.1:8081", "-http-tls-cert", "/certs/tls.crt"},
			wantErr: "http-tls-cert and http-tls-key must be set together",
		},
		{
			name:    "key without a certificate",
			args:    []string{"-http-addr", "127.0.0.1:8081", "-http-tls-key", "/certs/tls.key"},
			wantErr: "http-tls-cert and http-tls-key must be set together",
		},
		{
			name:    "pair without an address",
			args:    []string{"-http-tls-cert", "/certs/tls.crt", "-http-tls-key", "/certs/tls.key"},
			wantErr: "http-tls-cert requires http-addr",
		},
		{
			name: "public address without protection",
			args: []string{"-http-addr", ":8081",
				"-http-tls-cert", "/certs/tls.crt", "-http-tls-key", "/certs/tls.key"},
			wantErr: "not a loopback address",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)

			err := InitConfig(tc.args)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}

	t.Run("gate token and TLS on a public address", func(t *testing.T) {
		clearConfigEnv(t)

		err := InitConfig([]string{"-http-addr", ":8081", "-http-auth-token", "gate-secret",
			"-http-tls-cert", "/certs/tls.crt", "-http-tls-key", "/certs/tls.key"})
		if err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
	})
}

// TestInitConfig_HTTPStateless checks the sessionless mode switch: the endpoint is stateful by
// default, the mode comes from -http-stateless or HTTP_STATELESS, an explicit flag wins over the
// environment, and the flag requires a listen address like the other HTTP-only settings.
func TestInitConfig_HTTPStateless(t *testing.T) {
	t.Run("stateful by default", func(t *testing.T) {
		clearConfigEnv(t)
		t.Setenv("HTTP_ADDR", "127.0.0.1:8081")

		if err := InitConfig(nil); err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if Config.HTTP.Stateless {
			t.Error("HTTP.Stateless = true, want false by default")
		}
	})

	t.Run("flag", func(t *testing.T) {
		clearConfigEnv(t)

		if err := InitConfig([]string{"-http-addr", "127.0.0.1:8081", "-http-stateless"}); err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if !Config.HTTP.Stateless {
			t.Error("HTTP.Stateless = false, want true from the flag")
		}
	})

	t.Run("environment and flag override", func(t *testing.T) {
		clearConfigEnv(t)
		t.Setenv("HTTP_ADDR", "127.0.0.1:8081")
		t.Setenv("HTTP_STATELESS", "true")

		if err := InitConfig(nil); err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if !Config.HTTP.Stateless {
			t.Error("HTTP.Stateless = false, want true from the environment")
		}

		if err := InitConfig([]string{"-http-stateless=false"}); err != nil {
			t.Fatalf("InitConfig: %v", err)
		}
		if Config.HTTP.Stateless {
			t.Error("HTTP.Stateless = true, want false: the flag wins over the environment")
		}
	})

	t.Run("requires an address", func(t *testing.T) {
		clearConfigEnv(t)

		err := InitConfig([]string{"-http-stateless"})
		if err == nil || !strings.Contains(err.Error(), "http-stateless requires http-addr") {
			t.Errorf("InitConfig error = %v, want it to require http-addr", err)
		}
	})
}

// TestHTTPConfiguration_PlainHTTPOnPublicAddr checks the plain-HTTP warning condition of the MCP
// endpoint: a non-loopback listen address without TLS means the bearer token travels unencrypted,
// so the server warns; loopback addresses, TLS listeners and the stdio transport are not reported.
func TestHTTPConfiguration_PlainHTTPOnPublicAddr(t *testing.T) {
	cases := []struct {
		name string
		addr string
		cert string
		want bool
	}{
		{name: "public address without TLS", addr: ":8081", want: true},
		{name: "public address with TLS", addr: ":8081", cert: "/certs/tls.crt", want: false},
		{name: "loopback address without TLS", addr: "127.0.0.1:8081", want: false},
		{name: "localhost without TLS", addr: "localhost:8081", want: false},
		{name: "stdio", addr: "", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := HTTPConfiguration{Addr: tc.addr, TLSCert: tc.cert}
			if got := cfg.PlainHTTPOnPublicAddr(); got != tc.want {
				t.Errorf("PlainHTTPOnPublicAddr() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestKrettoConfiguration_InsecureURL checks the plain-HTTP warning condition: a non-loopback
// http:// kretto URL means the bearer token travels unencrypted, while https and loopback
// addresses (where the traffic never leaves the host) are not reported.
func TestKrettoConfiguration_InsecureURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{url: "http://kretto.kretto.svc:8080", want: true},
		{url: "http://10.1.2.3:8080", want: true},
		{url: "https://kretto.example.com", want: false},
		{url: "http://localhost:8080", want: false},
		{url: "http://127.0.0.1:8080", want: false},
		{url: "http://[::1]:8080", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.url, func(t *testing.T) {
			if got := (KrettoConfiguration{URL: tc.url}).InsecureURL(); got != tc.want {
				t.Errorf("InsecureURL() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestInitConfig_HTTPSessionTimeoutFlagOverridesEnv checks the documented priority for the session
// timeout: an explicitly set -http-session-timeout flag overrides HTTP_SESSION_TIMEOUT.
func TestInitConfig_HTTPSessionTimeoutFlagOverridesEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("HTTP_SESSION_TIMEOUT", "5m")

	if err := InitConfig([]string{"-http-session-timeout", "1h"}); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if Config.HTTP.SessionTimeout != time.Hour {
		t.Errorf("HTTP.SessionTimeout = %s, want the flag value %s", Config.HTTP.SessionTimeout, time.Hour)
	}
}

// TestInitConfig_HTTPFlagOverridesEnv checks the documented priority for the HTTP settings: an
// explicitly set flag wins over the environment variable, including an explicit false.
func TestInitConfig_HTTPFlagOverridesEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("HTTP_ADDR", "127.0.0.1:8081")
	t.Setenv("HTTP_FORWARD_TOKEN", "true")

	if err := InitConfig([]string{"-http-addr", "127.0.0.1:9090", "-http-forward-token=false"}); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	if Config.HTTP.Addr != "127.0.0.1:9090" {
		t.Errorf("HTTP.Addr = %q, want the flag value %q", Config.HTTP.Addr, "127.0.0.1:9090")
	}
	if Config.HTTP.ForwardToken {
		t.Error("HTTP.ForwardToken = true, want the flag value false")
	}
}

// TestInitConfig_HTTPValidation checks the transport startup rules: the gate and the forwarding
// own the same Authorization header, HTTP-only settings need a listen address, and a public
// listener without any protection is refused because it would expose the kretto token.
func TestInitConfig_HTTPValidation(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "gate token without an address",
			args:    []string{"-http-auth-token", "gate-secret"},
			wantErr: "http-auth-token requires http-addr",
		},
		{
			name:    "forwarding without an address",
			args:    []string{"-http-forward-token"},
			wantErr: "http-forward-token requires http-addr",
		},
		{
			name:    "gate and forwarding together",
			args:    []string{"-http-addr", "127.0.0.1:8081", "-http-auth-token", "gate-secret", "-http-forward-token"},
			wantErr: "mutually exclusive",
		},
		{
			name:    "public address without protection",
			args:    []string{"-http-addr", ":8081"},
			wantErr: "not a loopback address",
		},
		{
			name:    "malformed address",
			args:    []string{"-http-addr", "8081"},
			wantErr: "invalid http-addr",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)

			err := InitConfig(tc.args)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestInitConfig_HTTPLoopbackWithoutGate checks the allowed ungated mode: the endpoint without a
// gate may listen on a loopback address only, where no other host can reach it.
func TestInitConfig_HTTPLoopbackWithoutGate(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8081", "localhost:8081", "[::1]:8081"} {
		t.Run(addr, func(t *testing.T) {
			clearConfigEnv(t)

			if err := InitConfig([]string{"-http-addr", addr}); err != nil {
				t.Fatalf("InitConfig: %v", err)
			}
			if Config.HTTP.Addr != addr {
				t.Errorf("HTTP.Addr = %q, want %q", Config.HTTP.Addr, addr)
			}
		})
	}
}

// TestInitConfig_HTTPToolProfilesParsing checks the HTTP_TOOL_PROFILES parsing: profiles are
// separated by ';', each profile is "name=exposure" with the -tools syntax, so the same contour
// words select the tool exposure of one API client of the HTTP transport.
func TestInitConfig_HTTPToolProfilesParsing(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("HTTP_ADDR", ":8081")
	t.Setenv("HTTP_FORWARD_TOKEN", "true")
	t.Setenv("HTTP_TOOL_PROFILES", " mcp-ro = all ; mcp-rw=all:write ; ")

	if err := InitConfig(nil); err != nil {
		t.Fatalf("InitConfig: %v", err)
	}

	want := map[string]ToolsConfiguration{
		"mcp-ro": {Contours: AllContours()},
		"mcp-rw": {Contours: AllContours(), Write: AllContours()},
	}
	if !reflect.DeepEqual(Config.HTTP.ToolProfiles, want) {
		t.Errorf("HTTP.ToolProfiles = %+v, want %+v", Config.HTTP.ToolProfiles, want)
	}
}

// TestInitConfig_HTTPToolProfilesValidation checks the profile startup rules: a malformed profile
// list is rejected instead of exposing an unintended tool set, and profiles need the HTTP
// transport with token forwarding because the client name comes from the caller bearer token.
func TestInitConfig_HTTPToolProfilesValidation(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "profile without an exposure",
			args:    []string{"-http-addr", ":8081", "-http-forward-token", "-http-tool-profiles", "mcp-ro"},
			wantErr: "has no \"=\"",
		},
		{
			name:    "profile with an empty name",
			args:    []string{"-http-addr", ":8081", "-http-forward-token", "-http-tool-profiles", " =all"},
			wantErr: "empty name",
		},
		{
			name:    "duplicate profile name",
			args:    []string{"-http-addr", ":8081", "-http-forward-token", "-http-tool-profiles", "mcp-ro=all;mcp-ro=all:write"},
			wantErr: "duplicate profile name",
		},
		{
			name:    "unknown contour in a profile",
			args:    []string{"-http-addr", ":8081", "-http-forward-token", "-http-tool-profiles", "mcp-ro=all,foo"},
			wantErr: "unknown contour",
		},
		{
			name:    "empty profile list",
			args:    []string{"-http-addr", ":8081", "-http-forward-token", "-http-tool-profiles", " ; "},
			wantErr: "empty profile list",
		},
		{
			name:    "profiles without the HTTP transport",
			args:    []string{"-http-tool-profiles", "mcp-ro=all"},
			wantErr: "http-tool-profiles requires http-addr",
		},
		{
			name:    "profiles without token forwarding",
			args:    []string{"-http-addr", "127.0.0.1:8081", "-http-tool-profiles", "mcp-ro=all"},
			wantErr: "http-tool-profiles requires http-forward-token",
		},
		{
			name:    "forwarding with a configured kretto token",
			args:    []string{"-http-addr", "127.0.0.1:8081", "-http-forward-token"},
			env:     map[string]string{"KRETTO_TOKEN": "sk-configured"},
			wantErr: "http-forward-token and env KRETTO_TOKEN are mutually exclusive",
		},
		{
			name:    "malformed session timeout",
			args:    []string{"-http-session-timeout", "soon"},
			wantErr: "invalid HTTP_SESSION_TIMEOUT",
		},
		{
			name:    "zero session timeout",
			args:    []string{"-http-session-timeout", "0s"},
			wantErr: "must be positive",
		},
		{
			name:    "negative session timeout",
			args:    []string{"-http-session-timeout", "-1m"},
			wantErr: "must be positive",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			err := InitConfig(tc.args)
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}
