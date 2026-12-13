//go:build unix

package durablejsonl

import (
	"errors"
	"os"
	"syscall"
)

func syncParentDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		if errors.Is(syncErr, syscall.EINVAL) || errors.Is(syncErr, syscall.EBADF) || errors.Is(syncErr, syscall.ENOTSUP) || errors.Is(syncErr, syscall.EPERM) {
			return nil
		}
		return syncErr
	}
	return closeErr
}
