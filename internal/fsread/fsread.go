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
func File(path string) ([]byte, error) { return read(path, -1) }

// ErrTooLarge is the error for a file larger than the most the caller
// reads.
var ErrTooLarge = errors.New("larger than the most read")

// FileAtMost is File for a file of at most limit bytes: a larger one, or
// one that grows past it while read, fails with ErrTooLarge before more
// than limit bytes are held.
func FileAtMost(path string, limit int64) ([]byte, error) { return read(path, limit) }

// read reads the regular file at path, at most limit bytes of it unless
// limit is negative.
func read(path string, limit int64) ([]byte, error) {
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
	size := max(fi.Size(), 0)
	if limit >= 0 && size > limit {
		return nil, &fs.PathError{Op: "read", Path: path, Err: ErrTooLarge}
	}
	return fill(f, size, limit, path)
}

// fill reads r, which says it holds size bytes, to its end, refusing
// more than limit bytes when limit is not negative; path names it in an
// error.
func fill(r io.Reader, size, limit int64, path string) ([]byte, error) {
	// Read into a buffer of the size the file had when it was opened, and
	// one byte more to see its end in the same read, as os.ReadFile does:
	// growing a buffer from nothing allocates and copies the file several
	// times. The size is what the file says of itself, so no more than
	// maxPresize is taken on its word. A file that grew meanwhile is
	// still read to its end, or to limit and one byte more, past which
	// nothing is read.
	end := int64(1<<63 - 1)
	if limit >= 0 {
		end = limit + 1
	}
	data := make([]byte, 0, min(size+1, end, maxPresize))
	for {
		n, err := r.Read(data[len(data):min(int64(cap(data)), end)])
		data = data[:len(data)+n]
		if int64(len(data)) >= end {
			return nil, &fs.PathError{Op: "read", Path: path, Err: ErrTooLarge}
		}
		if err == io.EOF {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
		if len(data) == cap(data) {
			data = slices.Grow(data, len(data))
		}
	}
}

// maxPresize is the most read takes for a file before reading it.
const maxPresize = 64 << 20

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
