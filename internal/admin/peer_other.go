//go:build !linux && !darwin

package admin

import (
	"errors"
	"syscall"
)

// Without peer credentials the socket cannot tell who connected, so it
// refuses everyone rather than fall back to anything weaker.
func peerUID(syscall.RawConn) (int, error) {
	return -1, errors.New("peer credentials are unsupported on this platform")
}
