package corpus

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// pathMax is a variable so the buffer below is allocated on the heap, where
// it does not move while the kernel writes to it.
var pathMax = unix.PathMax

// storedResolved returns the path of an existing directory as the file
// system stores it, symbolic links resolved, in one call: the kernel keeps
// the path it opened under. It is what listing each directory above it
// finds (listings.storedPath), which in a temporary directory of many
// entries costs tens of milliseconds a call.
func storedResolved(p string) (string, bool) {
	f, err := os.Open(p)
	if err != nil {
		return "", false
	}
	defer f.Close()
	buf := make([]byte, pathMax)
	_, err = unix.FcntlInt(f.Fd(), unix.F_GETPATH, int(uintptr(unsafe.Pointer(&buf[0]))))
	runtime.KeepAlive(buf)
	if err != nil {
		return "", false
	}
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return string(buf[:n]), n > 0
}
