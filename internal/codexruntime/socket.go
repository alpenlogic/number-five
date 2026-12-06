package codexruntime

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ResolveSocket accepts this user's Unix socket, including Codex's owned
// symlink to its owned daemon socket, and returns the checked target path.
// File ownership alone is not host authority: runtime delivery separately
// pins the socket and verifies the spawning host and connection peer.
func ResolveSocket(socket string) (string, error) {
	path, _, err := resolveSocket(socket, os.Getuid())
	return path, err
}

func resolveSocket(socket string, uid int) (string, os.FileInfo, error) {
	owned := func(info os.FileInfo) bool {
		st, ok := info.Sys().(*syscall.Stat_t)
		return ok && int(st.Uid) == uid
	}
	path := socket
	info, err := os.Lstat(path)
	if err != nil {
		return "", nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if !owned(info) {
			return "", nil, fmt.Errorf("%s is a link not of this user's", socket)
		}
		if path, err = filepath.EvalSymlinks(socket); err != nil {
			return "", nil, err
		}
		if info, err = os.Lstat(path); err != nil {
			return "", nil, err
		}
	}
	if info.Mode()&os.ModeSocket == 0 || !owned(info) {
		return "", nil, fmt.Errorf("%s is not a socket of this user's", socket)
	}
	return path, info, nil
}
