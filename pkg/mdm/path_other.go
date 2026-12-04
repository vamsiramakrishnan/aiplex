//go:build !unix && !windows

package mdm

import "io/fs"

func adminOwned(string, fs.FileInfo) bool { return false }
func rootOwnedLink(fs.FileInfo) bool      { return false }
