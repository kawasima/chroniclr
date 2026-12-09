package fsread

import (
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAttributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type fileAttributeTagInfo struct{ FileAttributes, ReparseTag uint32 }

// open opens path to read; no FIFO stands in a directory here. With
// noFollow, the path's last name is opened itself, as O_NOFOLLOW does on
// Unix: a link or a junction there fails to open. Another reparse point,
// as of a deduplicated file or one a cloud service keeps, is a file read
// through its filter, so it is opened again, following it, and only as the
// file opened first.
func open(path string, noFollow bool) (*os.File, error) {
	if !noFollow {
		return os.Open(path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|windows.O_FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info fileAttributeTagInfo
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		f.Close()
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0:
		return f, nil
	case nameSurrogate(info.ReparseTag):
		f.Close()
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrReplaced}
	}
	defer f.Close()
	itself, err := f.Stat()
	if err != nil {
		return nil, err
	}
	g, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if through, err := g.Stat(); err != nil || !os.SameFile(itself, through) {
		g.Close()
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrReplaced}
	}
	return g, nil
}

// nameSurrogate reports whether a reparse point of tag stands for another
// name, as a symbolic link or a junction does (IsReparseTagNameSurrogate).
func nameSurrogate(tag uint32) bool { return tag&0x20000000 != 0 }
