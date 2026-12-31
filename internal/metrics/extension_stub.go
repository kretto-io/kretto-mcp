//go:build !enterprise

package metrics

// newExtension wires the extension point implementation
func newExtension() extension {
	return noopExtension{}
}
