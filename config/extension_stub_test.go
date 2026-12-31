//go:build !enterprise

package conf

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewExtension_IsNoop checks that the OSS build wires empty extension points: an extension
// file accidentally landing in the OSS tree would otherwise silently register its flags and
// change the validation of the configuration.
//
// Route: newExtension() -> noopExtension
func TestNewExtension_IsNoop(t *testing.T) {
	impl := newExtension()

	_, ok := impl.(noopExtension)
	assert.True(t, ok, "the OSS build wired a non-empty extension: %T", impl)
}

// TestNoopExtension_DoesNotChangeConfiguration checks that the OSS seam does nothing: registers
// no flags, reads no env, accepts the configuration without extra validation and does not
// declare the MCP HTTP endpoint authenticated by the extension.
//
// Route: configExtension.{RegisterFlags,LoadEnv,Validate,AuthConfigured}(...) -> no effect
func TestNoopExtension_DoesNotChangeConfiguration(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)

	before := 0
	fs.VisitAll(func(*flag.Flag) { before++ })

	cfg := &Configuration{flagsSet: map[string]bool{}}
	configExtension.RegisterFlags(fs, cfg)

	after := 0
	fs.VisitAll(func(*flag.Flag) { after++ })

	require.NoError(t, configExtension.LoadEnv(cfg))
	require.NoError(t, configExtension.Validate(cfg))

	assert.Equal(t, before, after, "the OSS build registered an extension flag")
	assert.False(t, configExtension.AuthConfigured(HTTPConfiguration{}), "the MCP HTTP endpoint is declared authenticated by the extension")
}
