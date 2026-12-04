//go:build unix

package mdm

import (
	"io/fs"
	"syscall"
)

func rootOwnedLink(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0
}
