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

// describe tells of the file at path from one handle to the path itself,
// following no link: what it is, its identity included, and the change
// time NTFS keeps for every file, with its metadata, which hold its
// identity too. Lstat reads the path
// otherwise, and the FileInfo it gives reads the file's identity from the
// path again when os.SameFile first asks, so neither tells of the file
// they were taken from; fi is not used. File systems without a change
// time, such as FAT, report zero, and the content is hashed. A file that
// could not be opened was not observed.
func describe(path string, _ os.FileInfo) (os.FileInfo, string, time.Time, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, "", time.Time{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, "", time.Time{}, err
	}
	var info fileBasicInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return nil, "", time.Time{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	var id windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &id); err != nil {
		return nil, "", time.Time{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.ChangeTime == 0 {
		return fi, "", time.Time{}, nil
	}
	// The volume and the file's index are its identity, as the device and
	// the inode are on Unix: a file put in its place is another file.
	meta := fmt.Sprintf("%d:%d:%d:%o:%d:%d:%d", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow,
		fi.Mode(), fi.Size(), info.LastWriteTime, info.ChangeTime)
	return fi, meta, changed(info.ChangeTime), nil
}

// changed is the time of a FILETIME, which counts 100 ns from 1601, taken
// in seconds and what remains so that no time overflows.
func changed(filetime int64) time.Time {
	const unixEpoch, perSecond = 116444736000000000, 10_000_000
	ticks := filetime - unixEpoch
	return time.Unix(ticks/perSecond, ticks%perSecond*100)
}
