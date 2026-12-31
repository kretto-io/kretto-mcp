package metrics

import "github.com/prometheus/client_golang/prometheus"

// extension is the set of metrics extension points
type extension interface {
	// RegisterCollectors registers the extension collectors with the registry of the instance
	RegisterCollectors(*prometheus.Registry)
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

var (
	_ extension = noopExtension{}

	// metricsExtension is the wired extension points
	metricsExtension = newExtension()
)

func (noopExtension) RegisterCollectors(*prometheus.Registry) {}
