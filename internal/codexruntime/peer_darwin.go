package codexruntime

import (
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// peer returns the process and user ID serving the other end of c.
func peer(c *net.UnixConn) (pid, uid int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *unix.Xucred
	var perr, cerr error
	if err := raw.Control(func(fd uintptr) {
		pid, perr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		cred, cerr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, 0, err
	}
	if perr != nil || cerr != nil {
		return 0, 0, fmt.Errorf("peer credentials: %v %v", perr, cerr)
	}
	return pid, int(cred.Uid), nil
}

// procStart identifies one incarnation of process pid by its start time.
func procStart(pid int) (string, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	t := kp.Proc.P_starttime
	if kp.Proc.P_pid != int32(pid) || (t.Sec == 0 && t.Usec == 0) {
		return "", fmt.Errorf("process %d not found", pid)
	}
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec), nil
}

func ownedByMe(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
