//go:build !enterprise

package conf

func newExtension() extension {
	return noopExtension{}
}
