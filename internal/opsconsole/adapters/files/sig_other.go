//go:build !unix

package files

import "os"

func sigOf(info os.FileInfo) signature {
	return signature{size: info.Size(), mtime: info.ModTime()}
}
