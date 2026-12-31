//go:build !enterprise

package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestNewExtension_IsNoop checks that the OSS build wires empty extension points: an extension
// file accidentally landing in the OSS tree would otherwise silently take over the
// authentication of the MCP HTTP endpoint.
//
// Route: newExtension() -> noopExtension
func TestNewExtension_IsNoop(t *testing.T) {
	impl := newExtension()

	_, ok := impl.(noopExtension)
	assert.True(t, ok, "the OSS build wired a non-empty extension: %T", impl)
}

// TestNoopExtension_DoesNotAuthenticate checks that the OSS seam accepts no token and does not
// declare the MCP HTTP endpoint authenticated by the extension: the built-in gate and forwarding
// token modes stay the only authentication of the OSS build.
//
// Route: httpExtension.{Authenticate,AuthConfigured}(...) -> no effect
func TestNoopExtension_DoesNotAuthenticate(t *testing.T) {
	name, ok := httpExtension.Authenticate(context.Background(), "test-token")

	assert.False(t, ok, "the OSS build authenticated a token through the extension")
	assert.Empty(t, name)
	assert.False(t, httpExtension.AuthConfigured(), "the MCP HTTP endpoint is declared authenticated by the extension")
}
