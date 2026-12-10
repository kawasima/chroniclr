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
// file opened first, which the path must still name itself once that is
// open. Unlike O_NOFOLLOW this is not one access: a link to the same file
// put there and taken away while the file is opened again is not seen,
// and the file read is the one the path named before and after.
func open(path string, noFollow bool) (*os.File, error) {
	if !noFollow {
		return os.Open(path)
	}
	f, reparse, err := itself(path)
	if err != nil || !reparse {
		return f, err
	}
	defer f.Close()
	first, err := f.Stat()
	if err != nil {
		return nil, err
	}
	g, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	through, err := g.Stat()
	if err == nil && os.SameFile(first, through) {
		var h *os.File
		if h, _, err = itself(path); err == nil {
			var last os.FileInfo
			last, err = h.Stat()
			h.Close()
			if err == nil && os.SameFile(first, last) {
				return g, nil
			}
		}
	}
	g.Close()
	return nil, &fs.PathError{Op: "open", Path: path, Err: ErrReplaced}
}

// itself opens the path's last name itself, following no reparse point,
// and reports whether it is one. A link or a junction fails with
// ErrReplaced.
func itself(path string) (*os.File, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|windows.O_FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, false, err
	}
	var info fileAttributeTagInfo
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		f.Close()
		return nil, false, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0:
		return f, false, nil
	case nameSurrogate(info.ReparseTag):
		f.Close()
		return nil, false, &fs.PathError{Op: "open", Path: path, Err: ErrReplaced}
	}
	return f, true, nil
}

// nameSurrogate reports whether a reparse point of tag stands for another
// name, as a symbolic link or a junction does (IsReparseTagNameSurrogate).
func nameSurrogate(tag uint32) bool { return tag&0x20000000 != 0 }
