//go:build unix

package files

import (
	"os"
	"syscall"
)

func sigOf(info os.FileInfo) signature {
	s := signature{size: info.Size(), mtime: info.ModTime()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.ino = uint64(st.Ino)
	}
	return s
}
