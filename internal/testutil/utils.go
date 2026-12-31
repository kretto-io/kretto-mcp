// Package testutil holds small test helpers ported from the kretto project (the certificate
// helpers of the tlsconfig and hotreload tests and the test logger).
// Ported from the kretto project (github.com/kretto-io/kretto, internal/testutil/utils.go),
// Apache License 2.0.
package testutil

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"kretto-mcp/log"
)

// GenerateTestCertificates creates valid test certificates on the fly
func GenerateTestCertificates(t *testing.T, certDir string, expired bool) (certPEM, keyPEM []byte) {
	t.Helper()

	// Generate the private key
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	var notBefore, notAfter time.Time
	if expired {
		notBefore = time.Now().Add(-2 * 365 * 24 * time.Hour)
		notAfter = time.Now().Add(-365 * 24 * time.Hour)
	} else {
		notBefore = time.Now()
		notAfter = time.Now().Add(365 * 24 * time.Hour)
	}

	// Build the certificate template
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName:   "test.dispatcher.local",
			Organization: []string{"Test Organization"},
		},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}

	// Create the self-signed certificate
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	require.NoError(t, err)

	// Encode the certificate as PEM
	certPEM = pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certDER,
	})

	// Encode the key as PEM
	keyPEM = pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})

	return certPEM, keyPEM
}

// WriteTestCertificates writes the certificates to the file system
func WriteTestCertificates(t *testing.T, certDir string, certPEM, keyPEM []byte) {
	t.Helper()

	certFile := filepath.Join(certDir, "tls.crt")
	keyFile := filepath.Join(certDir, "tls.key")
	caFile := filepath.Join(certDir, "ca.crt")

	err := os.WriteFile(certFile, certPEM, 0600)
	require.NoError(t, err)

	err = os.WriteFile(keyFile, keyPEM, 0600)
	require.NoError(t, err)

	err = os.WriteFile(caFile, certPEM, 0600)
	require.NoError(t, err)
}

// NewTestLogger creates a test logger bound to a testing.T. The logs show up with go test -v or
// when the test fails. Both *testing.T and *testing.B are supported.
func NewTestLogger(t zaptest.TestingT) *log.LoggerWrapper {
	zapLogger := zaptest.NewLogger(t, zaptest.WrapOptions(zap.AddCallerSkip(1), zap.IncreaseLevel(zapcore.ErrorLevel)))

	return &log.LoggerWrapper{
		SugaredLogger: zapLogger.Sugar(),
	}
}
