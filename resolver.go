package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"kretto-mcp/internal/kretto"
	"kretto-mcp/internal/ttlmap"
)

const (
	// maxResolvedClients bounds the token to client name cache
	maxResolvedClients = 1024
	// resolverCacheTTL drops a token to client name mapping that was not used for this long
	resolverCacheTTL = time.Hour

	// clientNameKey is the TokenInfo.Extra key carrying the kretto API client name of the caller
	clientNameKey = "kretto_client_name"
)

// clientResolver resolves the kretto API client name of a bearer token through
// GET /api/v1/auth/status and caches the answers
type clientResolver struct {
	client *kretto.Client

	names *ttlmap.Map[string, string]
}

// newClientResolver creates a resolver over the kretto client
func newClientResolver(client *kretto.Client) *clientResolver {
	return &clientResolver{
		client: client,
		names: ttlmap.New[string, string](ttlmap.Options[string, string]{
			TTL:      resolverCacheTTL,
			Capacity: maxResolvedClients,
		}),
	}
}

// apiClientName returns the kretto API client name of the token (the Secret key suffix `bearer-token-<name>`)
func (r *clientResolver) apiClientName(ctx context.Context, token string) (string, error) {
	if name, ok := r.cached(token); ok {
		return name, nil
	}

	status, err := r.client.AuthStatus(kretto.WithToken(ctx, token))
	if err != nil {
		return "", fmt.Errorf("auth status: %w", err)
	}

	if !status.Enabled {
		r.store(token, "")

		return "", nil
	}

	if !status.Authenticated {
		return "", errInvalidToken
	}

	name := ""
	if status.Username != nil {
		name = *status.Username
	}

	r.store(token, name)

	return name, nil
}

// cached returns the remembered client name of the token
func (r *clientResolver) cached(token string) (string, bool) {
	return r.names.Get(token)
}

// store remembers the client name of the token; a full cache starts over
func (r *clientResolver) store(token, name string) {
	r.names.Set(token, name)
}

// clientIdentity returns the session owner identity of the caller: the API client name when the
// token has one, the SHA-256 fingerprint of the token otherwise
func clientIdentity(token, name string) string {
	if name != "" {
		return name
	}

	sum := sha256.Sum256([]byte(token))

	return "sha256:" + hex.EncodeToString(sum[:])
}
