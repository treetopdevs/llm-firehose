//go:build !windows

// Package filelock is an advisory lock on an open file, held across processes
// and dropped by the system when its holder exits.
package filelock

import (
	"errors"
	"os"
	"syscall"
)

// TryLock takes the lock if no other open file holds it.
func TryLock(file *os.File) (bool, error) {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}

func Unlock(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}
