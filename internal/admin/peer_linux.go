package admin

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func peerUID(c syscall.RawConn) (int, error) {
	var uid int
	var cerr error
	err := c.Control(func(fd uintptr) {
		var u *unix.Ucred
		u, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if cerr == nil {
			uid = int(u.Uid)
		}
	})
	if err != nil {
		return -1, err
	}
	return uid, cerr
}
