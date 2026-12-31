package hotreload

import (
	"bytes"
	"context"
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"kretto-mcp/internal/files"
	"kretto-mcp/internal/testutil"
	"kretto-mcp/internal/tlsconfig"
)

// writeMaterialFiles creates ca.crt/tls.crt/tls.key in a temp directory and returns the paths
func writeMaterialFiles(t *testing.T) (caFile, certFile, keyFile string) {
	t.Helper()

	dir := t.TempDir()
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, dir, false)
	testutil.WriteTestCertificates(t, dir, certPEM, keyPEM)

	return filepath.Join(dir, "ca.crt"), filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
}

// loadMaterial reads the material from the files
func loadMaterial(t *testing.T, caFile, certFile, keyFile string) tlsconfig.Material {
	t.Helper()

	material, err := tlsconfig.LoadFromFiles(caFile, certFile, keyFile)
	require.NoError(t, err)

	return material
}

// caOnlyMaterial returns material that contains only the CA pool
func caOnlyMaterial(t *testing.T) tlsconfig.Material {
	t.Helper()

	caFile, _, _ := writeMaterialFiles(t)

	return loadMaterial(t, caFile, "", "")
}

// rewriteMaterialFiles overwrites cert/key with a new pair; tail adds newlines
// so that not only mtime changes but also the file size (the watcher fingerprint is mtime + size)
func rewriteMaterialFiles(t *testing.T, certFile, keyFile string, tail int) {
	t.Helper()

	certPEM, keyPEM := testutil.GenerateTestCertificates(t, "", false)

	require.NoError(t, os.WriteFile(certFile, append(certPEM, bytes.Repeat([]byte("\n"), tail)...), 0o600))
	require.NoError(t, os.WriteFile(keyFile, append(keyPEM, bytes.Repeat([]byte("\n"), tail)...), 0o600))
}

// TestNewSource_NothingToRotate returns nil when there is nothing to rotate
//
// Route: NewSource(material without CA and client certificate) -> nil
func TestNewSource_NothingToRotate(t *testing.T) {
	assert.Nil(t, NewSource(tlsconfig.Material{}, Options{Name: "Test TLS"}),
		"neither a CA pool nor a client certificate — connections use the static config")
}

// TestNewSource_KeepsOptions transfers files, interval and names into the source
//
// Route: Options -> NewSource -> Source{caFile, certFile, keyFile, interval, name, component}
func TestNewSource_KeepsOptions(t *testing.T) {
	caFile, certFile, keyFile := writeMaterialFiles(t)

	source := NewSource(loadMaterial(t, caFile, certFile, keyFile), Options{
		Name:      "Test TLS",
		Component: "test_component",
		CAFile:    caFile,
		CertFile:  certFile,
		KeyFile:   keyFile,
		Interval:  5 * time.Second,
	})
	require.NotNil(t, source)

	assert.Equal(t, caFile, source.caFile)
	assert.Equal(t, certFile, source.certFile)
	assert.Equal(t, keyFile, source.keyFile)
	assert.Equal(t, 5*time.Second, source.interval)
	assert.Equal(t, "Test TLS", source.name)
	assert.Equal(t, "test_component", source.component)
}

// TestNewSource_DefaultInterval substitutes the default interval if it is not set
//
// Route: Options{Interval: 0|-1s} -> NewSource -> files.DefaultWatchInterval
func TestNewSource_DefaultInterval(t *testing.T) {
	material := caOnlyMaterial(t)

	for _, interval := range []time.Duration{0, -time.Second} {
		source := NewSource(material, Options{Name: "Test TLS", Interval: interval})
		require.NotNil(t, source)
		assert.Equal(t, files.DefaultWatchInterval, source.interval, "interval %s", interval)
	}
}

// TestSource_Get serves the initial material, and a nil source is safe
//
// Route: NewSource -> Source.Get / Source.TLSConfig
func TestSource_Get(t *testing.T) {
	material := caOnlyMaterial(t)
	source := NewSource(material, Options{Name: "Test TLS"})
	require.NotNil(t, source)

	got, ok := source.Get()
	require.True(t, ok)
	assert.Equal(t, material.RootCAs, got.RootCAs)
	assert.Nil(t, got.Certificate)

	var nilSource *Source

	_, ok = nilSource.Get()
	assert.False(t, ok)
	assert.Nil(t, nilSource.TLSConfig(tlsconfig.Options{}))
}

// TestSource_TLSConfig assembles a hot config: the CA and the client certificate are taken from the source
//
// Route: source.TLSConfig -> tlsconfig.NewHot -> VerifyConnection / GetClientCertificate
func TestSource_TLSConfig(t *testing.T) {
	t.Run("CA only", func(t *testing.T) {
		caFile, _, _ := writeMaterialFiles(t)

		source := NewSource(loadMaterial(t, caFile, "", ""), Options{Name: "Test TLS", CAFile: caFile})
		require.NotNil(t, source)

		cfg := source.TLSConfig(tlsconfig.Options{ServerName: "redis.example.com"})

		assert.NotNil(t, cfg.VerifyConnection, "server verification goes through the source")
		assert.Nil(t, cfg.GetClientCertificate, "there is no client certificate — no callback is set")
		assert.Equal(t, "redis.example.com", cfg.ServerName)
	})

	t.Run("mTLS", func(t *testing.T) {
		caFile, certFile, keyFile := writeMaterialFiles(t)

		source := NewSource(loadMaterial(t, caFile, certFile, keyFile), Options{
			Name:     "Test TLS",
			CAFile:   caFile,
			CertFile: certFile,
			KeyFile:  keyFile,
		})
		require.NotNil(t, source)

		cfg := source.TLSConfig(tlsconfig.Options{})
		require.NotNil(t, cfg.GetClientCertificate)
		require.NotNil(t, cfg.VerifyConnection)

		certificate, err := cfg.GetClientCertificate(nil)
		require.NoError(t, err)
		require.NotNil(t, certificate)

		material, ok := source.Get()
		require.True(t, ok)
		assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
	})

	t.Run("mTLS without CA", func(t *testing.T) {
		_, certFile, keyFile := writeMaterialFiles(t)

		source := NewSource(loadMaterial(t, "", certFile, keyFile), Options{
			Name:     "Test TLS",
			CertFile: certFile,
			KeyFile:  keyFile,
		})
		require.NotNil(t, source, "a client certificate exists — the source is needed")

		cfg := source.TLSConfig(tlsconfig.Options{})

		require.NotNil(t, cfg.GetClientCertificate)
		require.NotNil(t, cfg.VerifyConnection, "server verification goes against the system roots instead of being disabled")

		material, ok := source.Get()
		require.True(t, ok)
		assert.Nil(t, material.RootCAs, "the CA file is not set — there is no pool to rotate")

		// Regression: without a CA pool the handshake must not be rejected by an internal config
		// build refusal — verification goes against the system roots (empty state = server without a certificate)
		err := cfg.VerifyConnection(tls.ConnectionState{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server did not provide a certificate")
		assert.NotContains(t, err.Error(), "CA pool is not available")
	})

	t.Run("insecure + mTLS", func(t *testing.T) {
		_, certFile, keyFile := writeMaterialFiles(t)

		source := NewSource(loadMaterial(t, "", certFile, keyFile), Options{
			Name:     "Test TLS",
			CertFile: certFile,
			KeyFile:  keyFile,
		})
		require.NotNil(t, source)

		cfg := source.TLSConfig(tlsconfig.Options{InsecureSkipVerify: true})

		require.NotNil(t, cfg.GetClientCertificate, "the certificate stays hot even without server verification")
		assert.Nil(t, cfg.VerifyConnection, "the CA is not verified — no callback is set")
		assert.True(t, cfg.InsecureSkipVerify)
	})
}

// TestSource_Reload_UpdatesMaterial re-reads the material from the files
//
// Route: files rewritten -> source.Reload -> store.Set -> Source.Get
func TestSource_Reload_UpdatesMaterial(t *testing.T) {
	caFile, certFile, keyFile := writeMaterialFiles(t)

	source := NewSource(loadMaterial(t, caFile, certFile, keyFile), Options{
		Name:     "Test TLS",
		CAFile:   caFile,
		CertFile: certFile,
		KeyFile:  keyFile,
	})
	require.NotNil(t, source)

	before, ok := source.Get()
	require.True(t, ok)

	rewriteMaterialFiles(t, certFile, keyFile, 1)

	require.NoError(t, source.Reload(context.Background(), nil))

	after, ok := source.Get()
	require.True(t, ok)
	assert.NotEqual(t, before.Certificate.Certificate, after.Certificate.Certificate, "the certificate is re-read")
}

// TestSource_Reload_KeepsMaterialOnError keeps the previous material if the file cannot be read
//
// Route: broken CA -> source.Reload -> error -> previous material in Source.Get
func TestSource_Reload_KeepsMaterialOnError(t *testing.T) {
	caFile, _, _ := writeMaterialFiles(t)

	source := NewSource(loadMaterial(t, caFile, "", ""), Options{Name: "Test TLS", CAFile: caFile})
	require.NotNil(t, source)

	before, ok := source.Get()
	require.True(t, ok)

	require.NoError(t, os.WriteFile(caFile, []byte("not a pem"), 0o600))

	err := source.Reload(context.Background(), nil)
	require.Error(t, err)

	after, ok := source.Get()
	require.True(t, ok)
	assert.Same(t, before.RootCAs, after.RootCAs, "the previous CA pool is kept")
}

// TestSource_NilSafe checks that a nil source does not panic
func TestSource_NilSafe(t *testing.T) {
	var nilSource *Source

	assert.NoError(t, nilSource.Reload(context.Background(), nil))
	assert.NotPanics(t, func() { nilSource.Run(context.Background(), nil) })
}

// TestSource_Run_ReloadsOnChange checks the files.Watcher -> Reload link
//
// Route: files changed -> files.Watcher -> Reload -> Source.Get
func TestSource_Run_ReloadsOnChange(t *testing.T) {
	caFile, certFile, keyFile := writeMaterialFiles(t)

	source := NewSource(loadMaterial(t, caFile, certFile, keyFile), Options{
		Name:      "Test TLS",
		Component: "test_component",
		CAFile:    caFile,
		CertFile:  certFile,
		KeyFile:   keyFile,
		Interval:  10 * time.Millisecond,
	})
	require.NotNil(t, source)

	before, ok := source.Get()
	require.True(t, ok)

	logger := testutil.NewTestLogger(t)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		source.Run(ctx, logger)
	}()

	// Rewrite the files until the source serves a different certificate: this way the test does not depend
	// on whether the watcher managed to take the initial fingerprints, nor on mtime granularity
	// (the file size grows on every step, see rewriteMaterialFiles)
	tail := 0

	require.Eventually(t, func() bool {
		tail++
		rewriteMaterialFiles(t, certFile, keyFile, tail)

		after, loaded := source.Get()
		if !loaded || after.Certificate == nil || before.Certificate == nil {
			return false
		}

		return !bytes.Equal(before.Certificate.Certificate[0], after.Certificate.Certificate[0])
	}, 10*time.Second, 20*time.Millisecond, "the material must be re-read after the files change")

	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watching must stop when the context is canceled")
	}
}

// TestSource_Run_RetriesFailedReload checks retrying the application: a read error (permissions)
// does not advance the fingerprint base, so the already written material is applied on the next
// tick instead of "until the next file rotation".
//
// Route: writeMaterialFiles -> chmod 000 tls.key -> Reload error (material not applied) ->
// chmod 600 (mtime/size unchanged) -> Reload ok -> Source.Get serves the NEW certificate
func TestSource_Run_RetriesFailedReload(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root permissions do not forbid reading — the scenario is not reproducible")
	}

	caFile, certFile, keyFile := writeMaterialFiles(t)

	source := NewSource(loadMaterial(t, caFile, certFile, keyFile), Options{
		Name:      "Test TLS",
		Component: "test_component",
		CAFile:    caFile,
		CertFile:  certFile,
		KeyFile:   keyFile,
		Interval:  10 * time.Millisecond,
	})
	require.NotNil(t, source)

	before, ok := source.Get()
	require.True(t, ok)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		source.Run(ctx, testutil.NewTestLogger(t))
	}()

	defer func() {
		cancel()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("watching must stop when the context is canceled")
		}
	}()

	// Rotation: the files already contain a new pair, but the key cannot be read — Reload fails.
	// chmod does not change mtime, so the fingerprint stays the same as on the failed attempt
	rewriteMaterialFiles(t, certFile, keyFile, 1)
	require.NoError(t, os.Chmod(keyFile, 0o000))

	// Let the watcher fail on reading at least once
	time.Sleep(100 * time.Millisecond)

	kept, ok := source.Get()
	require.True(t, ok)
	require.Equal(t, before.Certificate.Certificate[0], kept.Certificate.Certificate[0],
		"invalid material must not be applied")

	// "Repair" without content changes: the fingerprint is the same, the material can only arrive via a retry
	require.NoError(t, os.Chmod(keyFile, 0o600))

	require.Eventually(t, func() bool {
		current, loaded := source.Get()
		if !loaded || current.Certificate == nil {
			return false
		}

		return !bytes.Equal(before.Certificate.Certificate[0], current.Certificate.Certificate[0])
	}, 10*time.Second, 20*time.Millisecond, "a retry must apply the already written material")
}

// TestSource_Run_ReportsErrors does not fail if the file cannot be checked and stops on cancellation
//
// Route: path unavailable -> files.FingerprintsOf -> onError -> context cancellation
func TestSource_Run_ReportsErrors(t *testing.T) {
	// Path inside a regular file: stat returns ENOTDIR — this is not "no such file"
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))

	source := NewSource(caOnlyMaterial(t), Options{
		Name:     "Test TLS",
		CAFile:   filepath.Join(blocker, "ca.crt"),
		Interval: 10 * time.Millisecond,
	})
	require.NotNil(t, source)

	logger := testutil.NewTestLogger(t)

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)
		source.Run(ctx, logger)
	}()

	// Let the watcher report an error at least once
	time.Sleep(50 * time.Millisecond)

	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watching must stop when the context is canceled")
	}
}
