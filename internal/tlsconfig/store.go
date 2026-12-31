package tlsconfig

import (
	"crypto/tls"
	"fmt"

	"kretto-mcp/internal/hotvalue"
)

// Store is a concurrency-safe TLS material source
type Store struct {
	value *hotvalue.Value[Material]
}

// NewStore creates a source with the initial material
func NewStore(material Material) *Store {
	return &Store{
		value: hotvalue.New(material),
	}
}

// Get returns the current material and whether it exists
func (s *Store) Get() (Material, bool) {
	if s == nil || s.value == nil {
		return Material{}, false
	}

	return s.value.Get()
}

// Set replaces the material
func (s *Store) Set(material Material) {
	s.value.Store(material)
}

// HotClientCertificate returns a tls.Config.GetClientCertificate callback: the client
// certificate comes from the source on every handshake, so mTLS rotates without a restart
func HotClientCertificate(source Source) func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		material, ok := source()
		if !ok || material.Certificate == nil {
			return nil, fmt.Errorf("tlsconfig: client certificate is not available")
		}

		return material.Certificate, nil
	}
}

// HotServerCertificate returns a tls.Config.GetCertificate callback
func HotServerCertificate(source Source) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		material, ok := source()
		if !ok || material.Certificate == nil {
			return nil, fmt.Errorf("tlsconfig: server certificate is not available")
		}

		return material.Certificate, nil
	}
}
