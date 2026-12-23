//go:build !windows

package workspace

import "os"

func isLinkOrReparse(_ string, fi os.FileInfo) bool {
	return fi != nil && fi.Mode()&os.ModeSymlink != 0
}
