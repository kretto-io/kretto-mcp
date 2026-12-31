package tlsconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_GetReturnsInitialMaterial returns the material passed to the constructor
func TestStore_GetReturnsInitialMaterial(t *testing.T) {
	_, certFile, keyFile := writeTestTLSFiles(t)

	material, err := LoadFromFiles("", certFile, keyFile)
	require.NoError(t, err)

	store := NewStore(material)

	current, ok := store.Get()
	require.True(t, ok)
	assert.Equal(t, material.Certificate.Certificate, current.Certificate.Certificate)
}

// TestStore_SetReplacesMaterial replaces the material without recreating the source
func TestStore_SetReplacesMaterial(t *testing.T) {
	_, certFile1, keyFile1 := writeTestTLSFiles(t)
	_, certFile2, keyFile2 := writeTestTLSFiles(t)

	first, err := LoadFromFiles("", certFile1, keyFile1)
	require.NoError(t, err)

	second, err := LoadFromFiles("", certFile2, keyFile2)
	require.NoError(t, err)

	store := NewStore(first)
	store.Set(second)

	current, ok := store.Get()
	require.True(t, ok)
	assert.Equal(t, second.Certificate.Certificate, current.Certificate.Certificate)
}

// TestHotClientCertificate_ReturnsCurrentCertificate serves the certificate from the source.
//
// Route: Source -> HotClientCertificate -> (certificate, nil)
func TestHotClientCertificate_ReturnsCurrentCertificate(t *testing.T) {
	_, certFile, keyFile := writeTestTLSFiles(t)

	material, err := LoadFromFiles("", certFile, keyFile)
	require.NoError(t, err)

	callback := HotClientCertificate(func() (Material, bool) { return material, true })

	certificate, err := callback(nil)
	require.NoError(t, err)
	assert.Equal(t, material.Certificate.Certificate, certificate.Certificate)
}

// TestHotClientCertificate_Unavailable returns an error if there is no snapshot
func TestHotClientCertificate_Unavailable(t *testing.T) {
	callback := HotClientCertificate(func() (Material, bool) { return Material{}, false })

	certificate, err := callback(nil)
	require.Error(t, err)
	assert.Nil(t, certificate)
	assert.Contains(t, err.Error(), "client certificate is not available")
}

// TestHotClientCertificate_NoCertificate returns an error if the snapshot has no certificate
func TestHotClientCertificate_NoCertificate(t *testing.T) {
	caFile, _, _ := writeTestTLSFiles(t)

	material, err := LoadFromFiles(caFile, "", "")
	require.NoError(t, err)

	callback := HotClientCertificate(func() (Material, bool) { return material, true })

	_, err = callback(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "client certificate is not available")
}

// TestHotClientCertificate_PicksUpReplacedMaterial checks rotation: after the material is replaced
// in the source, the callback serves the new certificate without recreating the configuration.
//
// Route: Store.Set(new) -> HotClientCertificate(store.Get) -> a new certificate
func TestHotClientCertificate_PicksUpReplacedMaterial(t *testing.T) {
	_, certFile1, keyFile1 := writeTestTLSFiles(t)
	_, certFile2, keyFile2 := writeTestTLSFiles(t)

	first, err := LoadFromFiles("", certFile1, keyFile1)
	require.NoError(t, err)

	second, err := LoadFromFiles("", certFile2, keyFile2)
	require.NoError(t, err)

	store := NewStore(first)
	callback := HotClientCertificate(store.Get)

	certificate, err := callback(nil)
	require.NoError(t, err)
	require.Equal(t, first.Certificate.Certificate, certificate.Certificate)

	// "Rotation": the files are re-read, the source is updated
	store.Set(second)

	certificate, err = callback(nil)
	require.NoError(t, err)
	assert.Equal(t, second.Certificate.Certificate, certificate.Certificate)
	assert.NotEqual(t, first.Certificate.Certificate, certificate.Certificate)
}
