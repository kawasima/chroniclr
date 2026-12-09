package worktree

import (
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileBasicInfo is FILE_BASIC_INFO.
type fileBasicInfo struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	FileAttributes                                          uint32
	_                                                       uint32
}

// metadata reads the change time NTFS keeps for every file. File systems
// without one, such as FAT, report zero, and the content is hashed. A file
// that could not be opened was not observed.
func metadata(path string, fi os.FileInfo) (string, time.Time, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", time.Time{}, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", time.Time{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	var info fileBasicInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return "", time.Time{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.ChangeTime == 0 {
		return "", time.Time{}, nil
	}
	return fmt.Sprintf("%o:%d:%d:%d", fi.Mode(), fi.Size(), info.LastWriteTime, info.ChangeTime),
		changed(info.ChangeTime), nil
}

// changed is the time of a FILETIME, which counts 100 ns from 1601, taken
// in seconds and what remains so that no time overflows.
func changed(filetime int64) time.Time {
	const unixEpoch, perSecond = 116444736000000000, 10_000_000
	ticks := filetime - unixEpoch
	return time.Unix(ticks/perSecond, ticks%perSecond*100)
}
