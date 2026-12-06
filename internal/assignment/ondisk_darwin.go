package assignment

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"
)

const pathMax = 1024 // PATH_MAX, the size F_GETPATH requires

// onDisk returns dir as the volume spells it. macOS volumes usually ignore
// case (and Unicode form), so one folder can be named in several ways; hosts
// that ask the kernel for their folder see this one.
func onDisk(dir string) (string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var buf [pathMax]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return "", errno
	}
	n := bytes.IndexByte(buf[:], 0)
	if n < 0 {
		return "", syscall.ENAMETOOLONG
	}
	return string(buf[:n]), nil
}
