package worktree

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

func metadata(_ string, fi os.FileInfo) (string, time.Time, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", time.Time{}, nil
	}
	return fmt.Sprintf("%d:%d:%o:%d:%d.%d:%d.%d", st.Dev, st.Ino, st.Mode, st.Size,
		st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec), time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)), nil
}
