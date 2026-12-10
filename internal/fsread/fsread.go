// Package fsread reads what a path of a working tree holds, which other
// processes may change while it is read: it opens a path without waiting,
// so that a FIFO put where a file or a directory was examined opens at
// once, and reads it only as the kind of thing the caller reads there, a
// regular file or a directory, and, where the caller examined one, only
// as that file, still held by that name.
//
// It tells what is there when it is opened, never that it stays so: a
// caller that needs what it read to be what the path held checks the path
// again afterwards. A directory on the way to the path is followed as the
// system follows it, so one replaced by a link meanwhile leads elsewhere.
package fsread

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// ErrKind is the error for a path holding another kind of thing than the
// caller reads there.
var ErrKind = errors.New("not the kind of file read there")

// ErrReplaced is the error for a path holding another file than the one
// examined there.
var ErrReplaced = errors.New("not the file examined there")

// Open opens the regular file at path and, where examined is not nil, only
// when it is the file examined describes and the path names it itself: a
// link there now, even one to that file, is not the file examined, and
// fails to open. examined must hold the identity of the file when it was
// examined: on Windows a FileInfo from Lstat reads it from the path only
// when os.SameFile first asks, so one from a handle stands there.
func Open(path string, examined fs.FileInfo) (*os.File, error) {
	f, err := open(path, examined != nil)
	if err != nil {
		// Systems say a link failed to open in errors of their own.
		if fi, lerr := os.Lstat(path); examined != nil && lerr == nil && fi.Mode()&fs.ModeSymlink != 0 {
			err = &fs.PathError{Op: "open", Path: path, Err: ErrReplaced}
		}
		return nil, err
	}
	fi, err := f.Stat()
	switch {
	case err != nil:
	case !fi.Mode().IsRegular():
		err = &fs.PathError{Op: "open", Path: path, Err: ErrKind}
	case examined != nil && !os.SameFile(fi, examined):
		err = &fs.PathError{Op: "open", Path: path, Err: ErrReplaced}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// File reads the regular file at path, as os.ReadFile does, following
// links.
func File(path string) ([]byte, error) {
	f, err := open(path, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrKind}
	}
	// Read into a buffer of the size the file had when it was opened, and
	// one byte more to see its end in the same read, as os.ReadFile does:
	// growing a buffer from nothing allocates and copies the file several
	// times. A file that grew meanwhile is still read to its end.
	data := make([]byte, 0, max(fi.Size(), 0)+1)
	for {
		n, err := f.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if err == io.EOF {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
		if len(data) == cap(data) {
			data = append(data, 0)[:len(data)]
		}
	}
}

// Dir reads the directory at path, as os.ReadDir does, following links;
// what is not a directory cannot be read as one.
func Dir(path string) ([]os.DirEntry, error) {
	f, err := open(path, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}
