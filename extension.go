package main

import "context"

// extension is the set of MCP HTTP transport extension points
type extension interface {
	// Authenticate verifies the bearer token of a request through an extension sign-in method
	Authenticate(context.Context, string) (clientName string, ok bool)

	// AuthConfigured reports that the extension authenticates the MCP HTTP endpoint itself
	AuthConfigured() bool
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

var (
	_ extension = noopExtension{}

	// httpExtension is the wired extension points of the MCP HTTP transport
	httpExtension = newExtension()
)

func (noopExtension) Authenticate(context.Context, string) (string, bool) {
	return "", false
}

func (noopExtension) AuthConfigured() bool {
	return false
}
