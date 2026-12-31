package tlsconfig

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"kretto-mcp/internal/testutil"
)

// newTestCA creates a self-signed CA with the certificate signing right.
//
// A separate helper, not testutil.GenerateTestCertificates: its KeyUsage lacks
// KeyUsageCertSign, so the chain for VerifyPeer cannot be built.
func newTestCA(t *testing.T, dnsNames []string, ips []net.IP, notAfter time.Time) *x509.Certificate {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-2 * time.Hour),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)

	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)

	return cert
}

func testCertPool(certs ...*x509.Certificate) *x509.CertPool {
	pool := x509.NewCertPool()
	for _, cert := range certs {
		pool.AddCert(cert)
	}

	return pool
}

func connectionState(certs ...*x509.Certificate) tls.ConnectionState {
	return tls.ConnectionState{PeerCertificates: certs}
}

// writeTestTLSFiles puts ca.crt/tls.crt/tls.key into a temporary directory and returns the paths
func writeTestTLSFiles(t *testing.T) (caFile, certFile, keyFile string) {
	t.Helper()

	dir := t.TempDir()
	certPEM, keyPEM := testutil.GenerateTestCertificates(t, dir, false)
	testutil.WriteTestCertificates(t, dir, certPEM, keyPEM)

	return filepath.Join(dir, "ca.crt"), filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
}

// TestNew_DefaultMinVersion checks the default minimum TLS version.
func TestNew_DefaultMinVersion(t *testing.T) {
	cfg := New(Options{}, Material{})

	assert.Equal(t, uint16(tls.VersionTLS12), cfg.MinVersion)
	assert.Nil(t, cfg.RootCAs)
	assert.Empty(t, cfg.Certificates)
}

// TestNew_AppliesOptions checks passing static options through.
func TestNew_AppliesOptions(t *testing.T) {
	cfg := New(Options{
		MinVersion:         tls.VersionTLS13,
		ServerName:         "redis.example.com",
		InsecureSkipVerify: true,
	}, Material{})

	assert.Equal(t, uint16(tls.VersionTLS13), cfg.MinVersion)
	assert.Equal(t, "redis.example.com", cfg.ServerName)
	assert.True(t, cfg.InsecureSkipVerify)
}

// TestNew_WithMaterial checks transferring the material into the configuration.
//
// Route: Material{RootCAs, Certificate} -> New -> tls.Config
func TestNew_WithMaterial(t *testing.T) {
	caFile, certFile, keyFile := writeTestTLSFiles(t)

	material, err := LoadFromFiles(caFile, certFile, keyFile)
	require.NoError(t, err)

	cfg := New(Options{}, material)

	assert.Same(t, material.RootCAs, cfg.RootCAs)
	require.Len(t, cfg.Certificates, 1)
	assert.Equal(t, material.Certificate.Certificate, cfg.Certificates[0].Certificate)
}

// TestCertPoolFromPEM_Valid checks building the CA pool from PEM.
func TestCertPoolFromPEM_Valid(t *testing.T) {
	ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

	pool, err := CertPoolFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}))
	require.NoError(t, err)
	assert.NotNil(t, pool)
}

// TestCertPoolFromPEM_Invalid returns an error on data that is not a certificate.
func TestCertPoolFromPEM_Invalid(t *testing.T) {
	pool, err := CertPoolFromPEM([]byte("not a pem"))
	require.Error(t, err)
	assert.Nil(t, pool)
}

// TestLoadFromFiles_All checks loading the CA and the client certificate from disk.
func TestLoadFromFiles_All(t *testing.T) {
	caFile, certFile, keyFile := writeTestTLSFiles(t)

	material, err := LoadFromFiles(caFile, certFile, keyFile)
	require.NoError(t, err)
	assert.NotNil(t, material.RootCAs)
	assert.NotNil(t, material.Certificate)
}

// TestLoadFromFiles_EmptyPaths skips empty paths.
func TestLoadFromFiles_EmptyPaths(t *testing.T) {
	material, err := LoadFromFiles("", "", "")
	require.NoError(t, err)
	assert.Nil(t, material.RootCAs)
	assert.Nil(t, material.Certificate)
}

// TestLoadFromFiles_MissingCA returns an error when the CA file is missing.
func TestLoadFromFiles_MissingCA(t *testing.T) {
	_, err := LoadFromFiles(filepath.Join(t.TempDir(), "missing.crt"), "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read CA certificate")
}

// TestLoadFromFiles_InvalidCA returns an error on an invalid PEM.
func TestLoadFromFiles_InvalidCA(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.crt")
	require.NoError(t, os.WriteFile(bad, []byte("not a pem"), 0o600))

	_, err := LoadFromFiles(bad, "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to parse CA certificate")
}

// TestLoadFromFiles_MismatchedKey returns an error when the certificate and key do not match.
func TestLoadFromFiles_MismatchedKey(t *testing.T) {
	dir := t.TempDir()
	certPEM, _ := testutil.GenerateTestCertificates(t, dir, false)
	_, otherKeyPEM := testutil.GenerateTestCertificates(t, dir, false)

	certFile := filepath.Join(dir, "a.crt")
	keyFile := filepath.Join(dir, "b.key")
	require.NoError(t, os.WriteFile(certFile, certPEM, 0o600))
	require.NoError(t, os.WriteFile(keyFile, otherKeyPEM, 0o600))

	_, err := LoadFromFiles("", certFile, keyFile)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load certificate")
}

// TestLoadFromFiles_CertWithoutKey does not load a certificate without a key.
func TestLoadFromFiles_CertWithoutKey(t *testing.T) {
	_, certFile, _ := writeTestTLSFiles(t)

	material, err := LoadFromFiles("", certFile, "")
	require.NoError(t, err)
	assert.Nil(t, material.Certificate)
}

// TestLoadServerCertificate checks the server certificate loader of the HTTPS listener: the
// certificate and its key are read from disk, no CA pool is built (the server does not verify
// anybody), and a missing pair or a broken PEM fails at startup instead of on the first handshake.
func TestLoadServerCertificate(t *testing.T) {
	_, certFile, keyFile := writeTestTLSFiles(t)

	t.Run("valid pair", func(t *testing.T) {
		material, err := LoadServerCertificate(certFile, keyFile)
		require.NoError(t, err)
		require.NotNil(t, material.Certificate)
		assert.Nil(t, material.RootCAs, "a server certificate is not a CA pool")
	})

	t.Run("both files are required", func(t *testing.T) {
		_, err := LoadServerCertificate(certFile, "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "certificate and key files are required")
	})

	t.Run("missing file", func(t *testing.T) {
		_, err := LoadServerCertificate(filepath.Join(t.TempDir(), "missing.crt"), keyFile)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to load certificate")
	})
}

// TestNewHot_NilSource returns the base configuration without callbacks.
func TestNewHot_NilSource(t *testing.T) {
	cfg := NewHot(Options{}, nil)

	assert.Nil(t, cfg.GetClientCertificate)
	assert.Nil(t, cfg.VerifyConnection)
	assert.False(t, cfg.InsecureSkipVerify)
}

// TestNewHot_InsecureSkipVerify does not set CA verification when server verification is disabled:
// the CA pool is not used in this mode anyway
func TestNewHot_InsecureSkipVerify(t *testing.T) {
	ca := newTestCA(t, nil, nil, time.Now().Add(time.Hour))
	source := func() (Material, bool) { return Material{RootCAs: testCertPool(ca)}, true }

	cfg := NewHot(Options{InsecureSkipVerify: true}, source)

	assert.Nil(t, cfg.GetClientCertificate, "there is no client certificate — no callback is needed")
	assert.Nil(t, cfg.VerifyConnection, "server verification is disabled — no manual check is set")
	assert.True(t, cfg.InsecureSkipVerify)
}

// TestNewHot_InsecureSkipVerify_RotatesClientCertificate: with an explicit InsecureSkipVerify the client
// certificate (mTLS) is still taken from the source — otherwise rotation would not work for clients
// that do not verify the server certificate (a self-signed server + mTLS).
//
// Route: Options{InsecureSkipVerify} -> GetClientCertificate -> Source -> a new certificate
func TestNewHot_InsecureSkipVerify_RotatesClientCertificate(t *testing.T) {
	_, certFile1, keyFile1 := writeTestTLSFiles(t)
	_, certFile2, keyFile2 := writeTestTLSFiles(t)

	first, err := LoadFromFiles("", certFile1, keyFile1)
	require.NoError(t, err)

	second, err := LoadFromFiles("", certFile2, keyFile2)
	require.NoError(t, err)

	current := first
	cfg := NewHot(Options{InsecureSkipVerify: true}, func() (Material, bool) { return current, true })

	require.NotNil(t, cfg.GetClientCertificate, "the certificate stays hot even without server verification")
	assert.Nil(t, cfg.VerifyConnection, "the CA is not verified — no callback is needed")
	assert.True(t, cfg.InsecureSkipVerify)
	assert.Empty(t, cfg.Certificates, "a hot config has no static certificate")

	cert, err := cfg.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.Equal(t, first.Certificate.Certificate, cert.Certificate)

	// "Rotation": the source starts serving other material
	current = second

	cert, err = cfg.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.Equal(t, second.Certificate.Certificate, cert.Certificate)
	assert.NotEqual(t, first.Certificate.Certificate, cert.Certificate)
}

// TestNewHot_ClientCertificateFromSource checks that the client certificate is taken
// from the source on every access (hot replacement without recreating the configuration).
//
// Route: Source -> GetClientCertificate -> the current *tls.Certificate
func TestNewHot_ClientCertificateFromSource(t *testing.T) {
	_, certFile1, keyFile1 := writeTestTLSFiles(t)
	_, certFile2, keyFile2 := writeTestTLSFiles(t)

	first, err := LoadFromFiles("", certFile1, keyFile1)
	require.NoError(t, err)

	second, err := LoadFromFiles("", certFile2, keyFile2)
	require.NoError(t, err)

	current := first
	cfg := NewHot(Options{}, func() (Material, bool) { return current, true })

	require.NotNil(t, cfg.GetClientCertificate)

	cert, err := cfg.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.Equal(t, first.Certificate.Certificate, cert.Certificate)

	// "Rotation": the source starts serving other material
	current = second

	cert, err = cfg.GetClientCertificate(nil)
	require.NoError(t, err)
	assert.Equal(t, second.Certificate.Certificate, cert.Certificate)
	assert.NotEqual(t, first.Certificate.Certificate, cert.Certificate)
}

// TestNewHot_WithoutClientCertificate does not set the client certificate callback if it is absent
// in the material (a "CA only" configuration): the certificate is simply not sent instead of failing with an error.
func TestNewHot_WithoutClientCertificate(t *testing.T) {
	cfg := NewHot(Options{}, func() (Material, bool) { return Material{RootCAs: x509.NewCertPool()}, true })

	assert.Nil(t, cfg.GetClientCertificate, "there is no client certificate — no callback is needed")
	assert.NotNil(t, cfg.VerifyConnection, "server verification goes through VerifyConnection")
	assert.True(t, cfg.InsecureSkipVerify, "the standard check is replaced by a manual one")
}

// TestNewHot_ClientCertificateLostAfterRotation returns an error if the client certificate was present
// at build time and disappeared after rotation — fail-loud instead of a silent send without a certificate.
func TestNewHot_ClientCertificateLostAfterRotation(t *testing.T) {
	_, certFile, keyFile := writeTestTLSFiles(t)

	loaded, err := LoadFromFiles("", certFile, keyFile)
	require.NoError(t, err)

	material := loaded

	cfg := NewHot(Options{}, func() (Material, bool) { return material, true })
	require.NotNil(t, cfg.GetClientCertificate)

	certificate, err := cfg.GetClientCertificate(nil)
	require.NoError(t, err)
	require.NotNil(t, certificate)

	// "Rotation" came without a client certificate
	material = Material{}

	_, err = cfg.GetClientCertificate(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "client certificate is not available")
}

// TestNewServer checks the TLS configuration of an HTTPS listener: the minimum version is TLS 1.2,
// the client-only options of Options do not leak into the server configuration, the certificate
// comes from the source on every handshake (rotation without a restart), and a source without a
// certificate fails loudly instead of serving nothing.
//
// Route: NewServer -> GetCertificate -> Source -> the current *tls.Certificate
func TestNewServer(t *testing.T) {
	_, certFile1, keyFile1 := writeTestTLSFiles(t)
	_, certFile2, keyFile2 := writeTestTLSFiles(t)

	first, err := LoadServerCertificate(certFile1, keyFile1)
	require.NoError(t, err)

	second, err := LoadServerCertificate(certFile2, keyFile2)
	require.NoError(t, err)

	t.Run("without source", func(t *testing.T) {
		cfg := NewServer(Options{}, nil)

		assert.Equal(t, uint16(DefaultMinVersion), cfg.MinVersion)
		assert.Nil(t, cfg.GetCertificate, "no source — no callback")
	})

	t.Run("client options are ignored", func(t *testing.T) {
		cfg := NewServer(Options{ServerName: "kretto.invalid", InsecureSkipVerify: true}, nil)

		assert.Empty(t, cfg.ServerName)
		assert.False(t, cfg.InsecureSkipVerify)
	})

	t.Run("certificate comes from the source and rotates", func(t *testing.T) {
		current := first
		cfg := NewServer(Options{}, func() (Material, bool) { return current, true })

		require.NotNil(t, cfg.GetCertificate)
		assert.Empty(t, cfg.Certificates, "a hot config has no static certificate")

		cert, err := cfg.GetCertificate(nil)
		require.NoError(t, err)
		assert.Equal(t, first.Certificate.Certificate, cert.Certificate)

		// "Rotation": the source starts serving other material
		current = second

		cert, err = cfg.GetCertificate(nil)
		require.NoError(t, err)
		assert.Equal(t, second.Certificate.Certificate, cert.Certificate)
		assert.NotEqual(t, first.Certificate.Certificate, cert.Certificate)
	})

	t.Run("certificate lost after rotation", func(t *testing.T) {
		current := first
		cfg := NewServer(Options{}, func() (Material, bool) { return current, true })

		// "Rotation" came without a server certificate
		current = Material{}

		_, err := cfg.GetCertificate(nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server certificate is not available")
	})
}

// TestNewHot_VerifyConnection_WithoutCA checks the manual verification semantics when there is no CA pool:
// the server certificate is verified against the system roots (as in New) instead of being rejected with
// "no CA pool"; a source without material is fail-loud (the check must not be silently skipped).
//
// Route: NewHot -> VerifyConnection -> VerifyPeer(roots=nil) -> x509.Verify (system roots)
func TestNewHot_VerifyConnection_WithoutCA(t *testing.T) {
	t.Run("certificate chain falls back to system roots", func(t *testing.T) {
		cfg := NewHot(Options{}, func() (Material, bool) { return Material{}, true })

		require.NotNil(t, cfg.VerifyConnection, "the manual check is set even without a CA pool")
		assert.True(t, cfg.InsecureSkipVerify, "the standard check is replaced by a manual one")

		// There is no CA pool → verification goes against the system roots: a self-signed CA gets
		// a chain error, but not a config build rejection. The positive case (a server with a publicly
		// trusted certificate) is not reproducible offline — the test has no private key for a certificate
		// from the system pool; both cases go the same x509.Verify(Roots: nil) path.
		ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

		err := cfg.VerifyConnection(connectionState(ca))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server certificate verification failed")
		assert.NotContains(t, err.Error(), "CA pool is not available")
	})

	t.Run("server without certificate is rejected", func(t *testing.T) {
		cfg := NewHot(Options{}, func() (Material, bool) { return Material{}, true })

		err := cfg.VerifyConnection(tls.ConnectionState{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "server did not provide a certificate")
	})

	t.Run("client certificate without CA stays hot", func(t *testing.T) {
		_, certFile, keyFile := writeTestTLSFiles(t)

		material, err := LoadFromFiles("", certFile, keyFile)
		require.NoError(t, err)
		require.Nil(t, material.RootCAs, "the CA file is not set — trusting the system roots")

		cfg := NewHot(Options{}, func() (Material, bool) { return material, true })

		require.NotNil(t, cfg.GetClientCertificate, "the mTLS certificate is taken from the source")
		require.NotNil(t, cfg.VerifyConnection, "server verification is not disabled")

		certificate, err := cfg.GetClientCertificate(nil)
		require.NoError(t, err)
		require.NotNil(t, certificate)
	})

	t.Run("source without material fails loud", func(t *testing.T) {
		cfg := NewHot(Options{}, func() (Material, bool) { return Material{}, false })

		require.NotNil(t, cfg.VerifyConnection, "the check must not be silently skipped")
		assert.Error(t, cfg.VerifyConnection(tls.ConnectionState{}))
	})
}

// TestNewHot_VerifyConnection_Valid checks end-to-end server verification through VerifyPeer.
func TestNewHot_VerifyConnection_Valid(t *testing.T) {
	ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

	cfg := NewHot(Options{ServerName: "service.local"}, func() (Material, bool) {
		return Material{RootCAs: testCertPool(ca)}, true
	})

	require.NoError(t, cfg.VerifyConnection(connectionState(ca)))
	assert.True(t, cfg.InsecureSkipVerify, "manual verification implies InsecureSkipVerify")
}

// TestVerifyPeer_Valid checks successful verification of the chain and the SNI name.
func TestVerifyPeer_Valid(t *testing.T) {
	ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

	state := tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{ca},
		ServerName:       "service.local",
	}

	require.NoError(t, VerifyPeer(state, testCertPool(ca), ""))
}

// TestVerifyPeer_FallbackName uses the fallback name when SNI is empty.
func TestVerifyPeer_FallbackName(t *testing.T) {
	ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

	require.NoError(t, VerifyPeer(connectionState(ca), testCertPool(ca), "service.local"))
}

// TestVerifyPeer_WrongCA rejects a certificate signed by another CA.
func TestVerifyPeer_WrongCA(t *testing.T) {
	ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))
	other := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

	state := tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{ca},
		ServerName:       "service.local",
	}

	err := VerifyPeer(state, testCertPool(other), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "verification failed")
}

// TestVerifyPeer_NameMismatch rejects a certificate with a different host name.
func TestVerifyPeer_NameMismatch(t *testing.T) {
	ca := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(time.Hour))

	state := tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{ca},
		ServerName:       "wrong.local",
	}

	require.Error(t, VerifyPeer(state, testCertPool(ca), ""))
}

// TestVerifyPeer_EmptyChain rejects a handshake without a server certificate.
func TestVerifyPeer_EmptyChain(t *testing.T) {
	err := VerifyPeer(tls.ConnectionState{}, testCertPool(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not provide a certificate")
}

// TestVerifyPeer_Expired rejects an expired certificate.
func TestVerifyPeer_Expired(t *testing.T) {
	expired := newTestCA(t, []string{"service.local"}, nil, time.Now().Add(-time.Hour))

	state := tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{expired},
		ServerName:       "service.local",
	}

	require.Error(t, VerifyPeer(state, testCertPool(expired), ""))
}
