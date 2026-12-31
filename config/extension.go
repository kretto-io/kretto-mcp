package conf

import "flag"

// extension is the set of configuration extension points
type extension interface {
	// RegisterFlags registers the extension flags
	RegisterFlags(*flag.FlagSet, *Configuration)

	// LoadEnv reads the extension settings from the environment (an explicit flag wins)
	LoadEnv(*Configuration) error

	// Validate checks the extension settings
	Validate(*Configuration) error

	// AuthConfigured reports that the extension authenticates the MCP HTTP endpoint itself:
	AuthConfigured(HTTPConfiguration) bool
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

var (
	_ extension = noopExtension{}

	configExtension = newExtension()
)

func (noopExtension) RegisterFlags(*flag.FlagSet, *Configuration) {}

func (noopExtension) LoadEnv(*Configuration) error {
	return nil
}

func (noopExtension) Validate(*Configuration) error {
	return nil
}

func (noopExtension) AuthConfigured(HTTPConfiguration) bool {
	return false
}
