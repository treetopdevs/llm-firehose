//go:build !darwin && !linux

package projection

import "os"

func fileIdentityMeta(_ os.FileInfo) (inode uint64, ctimeNano int64) {
	return 0, 0
}
