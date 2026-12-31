package tlsconfig

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// DefaultMinVersion is the minimum TLS version
const DefaultMinVersion = tls.VersionTLS12

// Material is the current TLS material for a connection
type Material struct {
	// RootCAs are the trusted CAs; nil means the system roots
	RootCAs *x509.CertPool

	// Certificate is the client certificate with its key (mTLS); nil means none
	Certificate *tls.Certificate
}

// Options are the static TLS configuration parameters
type Options struct {
	// MinVersion is the minimum TLS version; 0 means DefaultMinVersion
	MinVersion uint16

	// ServerName is the SNI/host name used to verify the server certificate
	ServerName string

	// InsecureSkipVerify disables server certificate verification
	InsecureSkipVerify bool
}

// Source yields the current TLS material
type Source func() (Material, bool)

// New builds a *tls.Config from a material snapshot
func New(opts Options, material Material) *tls.Config {
	cfg := base(opts)

	if material.RootCAs != nil {
		cfg.RootCAs = material.RootCAs
	}

	if material.Certificate != nil {
		cfg.Certificates = []tls.Certificate{*material.Certificate}
	}

	return cfg
}

// NewHot builds a *tls.Config that takes the current material from the source on every
// handshake: both the CA pool (via VerifyConnection) and the client certificate (when the
// material holds one) are refreshed without rebuilding the configuration
func NewHot(opts Options, source Source) *tls.Config {
	cfg := base(opts)

	if source == nil {
		return cfg
	}

	if material, ok := source(); ok && material.Certificate != nil {
		cfg.GetClientCertificate = HotClientCertificate(source)
	}

	if cfg.InsecureSkipVerify {
		return cfg
	}

	serverName := opts.ServerName

	cfg.InsecureSkipVerify = true
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		material, ok := source()
		if !ok {
			return errors.New("tlsconfig: TLS material is not available")
		}

		// material.RootCAs == nil means VerifyPeer verifies against the system roots
		return VerifyPeer(state, material.RootCAs, serverName)
	}

	return cfg
}

// NewServer builds a *tls.Config for a TLS server that takes the server certificate from the
// source on every handshake
func NewServer(opts Options, source Source) *tls.Config {
	cfg := base(Options{
		MinVersion: opts.MinVersion,
	})

	if source != nil {
		cfg.GetCertificate = HotServerCertificate(source)
	}

	return cfg
}

// VerifyPeer verifies the server certificate chain and host name against the given CA pool.
// An empty pool (roots == nil) trusts the system roots (x509.Verify supplies them itself): the
// same semantics as Material.RootCAs and the regular tls.Config verification
func VerifyPeer(state tls.ConnectionState, roots *x509.CertPool, fallbackName string) error {
	if len(state.PeerCertificates) == 0 {
		return errors.New("tlsconfig: server did not provide a certificate")
	}

	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}

	name := state.ServerName
	if name == "" {
		name = fallbackName
	}

	_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		DNSName:       name,
	})
	if err != nil {
		return fmt.Errorf("tlsconfig: server certificate verification failed: %w", err)
	}

	return nil
}

// LoadFromFiles reads the CA and the client certificate from disk
func LoadFromFiles(caFile, certFile, keyFile string) (Material, error) {
	var material Material

	if caFile != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return Material{}, fmt.Errorf("failed to read CA certificate %s: %w", caFile, err)
		}

		pool, err := CertPoolFromPEM(pemData)
		if err != nil {
			return Material{}, fmt.Errorf("failed to parse CA certificate %s: %w", caFile, err)
		}

		material.RootCAs = pool
	}

	if certFile != "" && keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return Material{}, fmt.Errorf("failed to load certificate %s: %w", certFile, err)
		}

		material.Certificate = &cert
	}

	return material, nil
}

// LoadServerCertificate reads the certificate and the private key of a TLS server (both files are
// required): the certificate is served by the server and is not a CA pool
func LoadServerCertificate(certFile, keyFile string) (Material, error) {
	material, err := LoadFromFiles("", certFile, keyFile)
	if err != nil {
		return Material{}, err
	}

	if material.Certificate == nil {
		return Material{}, errors.New("server certificate: the certificate and key files are required")
	}

	return material, nil
}

// CertPoolFromPEM builds a CA pool from PEM data
func CertPoolFromPEM(pemData []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, errors.New("no certificates found in PEM data")
	}

	return pool, nil
}

func base(opts Options) *tls.Config {
	minVersion := opts.MinVersion
	if minVersion == 0 {
		minVersion = DefaultMinVersion
	}

	return &tls.Config{
		MinVersion:         minVersion,
		ServerName:         opts.ServerName,
		InsecureSkipVerify: opts.InsecureSkipVerify,
	}
}
