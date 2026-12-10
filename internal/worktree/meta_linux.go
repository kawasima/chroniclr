package worktree

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// describe returns what fi, as Lstat gave it of the path, tells of the
// file: fi itself, and the metadata and change time its one access read.
func describe(_ string, fi os.FileInfo) (os.FileInfo, string, time.Time, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi, "", time.Time{}, nil
	}
	return fi, fmt.Sprintf("%d:%d:%o:%d:%d.%d:%d.%d", st.Dev, st.Ino, st.Mode, st.Size,
		st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec), time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)), nil
}
