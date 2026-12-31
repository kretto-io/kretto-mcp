//go:build !enterprise

package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
)

// TestNewExtension_IsNoop checks that the OSS build wires empty extension points: an extension
// file accidentally landing in the OSS tree would otherwise silently register its collectors
// into the registry of every server instance.
//
// Route: newExtension() -> noopExtension
func TestNewExtension_IsNoop(t *testing.T) {
	impl := newExtension()

	_, ok := impl.(noopExtension)
	assert.True(t, ok, "the OSS build wired a non-empty extension: %T", impl)
}

// TestNoopExtension_RegistersNoCollectors checks that the OSS seam adds no series to the
// registry: the metric set of the OSS build stays the documented kretto_mcp_* families.
//
// Route: metricsExtension.RegisterCollectors(...) -> no series
func TestNoopExtension_RegistersNoCollectors(t *testing.T) {
	registry := prometheus.NewRegistry()
	metricsExtension.RegisterCollectors(registry)

	families, err := registry.Gather()
	assert.NoError(t, err)
	assert.Empty(t, families, "the OSS build registered an extension collector")
}
