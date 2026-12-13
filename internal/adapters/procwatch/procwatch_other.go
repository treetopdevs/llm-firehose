//go:build !darwin && !linux

package procwatch

// DefaultLister falls back to PSLister on platforms without a native lister.
func DefaultLister() Lister {
	return PSLister{}
}
