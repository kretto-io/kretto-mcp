//go:build !enterprise

package main

// newExtension wires the extension point implementation
func newExtension() extension {
	return noopExtension{}
}
