//go:build !unix

package durablejsonl

// syncParentDir is a no-op on non-Unix platforms (such as Windows) where
// flushing a directory handle is unsupported.
func syncParentDir(_ string) error {
	return nil
}
