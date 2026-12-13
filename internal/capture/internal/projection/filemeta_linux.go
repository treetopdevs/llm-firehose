//go:build linux

package projection

import (
	"os"
	"syscall"
)

func fileIdentityMeta(fi os.FileInfo) (inode uint64, ctimeNano int64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st != nil {
		return st.Ino, st.Ctim.Nano()
	}
	return 0, 0
}
