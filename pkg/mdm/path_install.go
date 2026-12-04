package mdm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type installLocation struct {
	path     string
	boundary string
}

func resolveInstallLocation(system, target, root string) (installLocation, error) {
	if root == "" && system == OSWindows {
		return windowsInstallLocation(target)
	}
	if system == OSMacOS && strings.HasPrefix(target, "/etc/") {
		// /etc is a root-owned alias to /private/etc on stock macOS.
		// Resolve only that OS alias. All target descendants still get the
		// normal ownership and symlink checks on their canonical path.
		etc := filepath.Join(root, "/etc")
		info, err := os.Lstat(etc)
		if err != nil {
			return installLocation{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(etc)
			if err != nil || (link != "private/etc" && link != "/private/etc") || (root == "" && !rootOwnedLink(info)) {
				return installLocation{}, fmt.Errorf("unexpected macOS /etc alias")
			}
			target = "/private" + target
		}
	}
	return installLocation{filepath.Join(root, target), root}, nil
}
