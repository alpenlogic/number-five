package adminstore

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrOwned reports that another running switch already owns the database.
var ErrOwned = errors.New("another 5xb process owns this administrative database")

// RuntimeOwner is the running switch's exclusive claim on its database. Only
// the process serving calls takes it; tools that only provision or query
// open the database without it.
//
// Holding it proves that no other cooperating switch process on this host
// owns the database, so calls an earlier owner left unterminated belong to a
// process that has exited. That proof covers cooperating 5xb processes on
// a local filesystem only: a lock over a network filesystem, or a process
// that ignores the lock, is outside it.
type RuntimeOwner struct{ f *os.File }

// AcquireRuntimeOwner takes the exclusive lock beside the database at path,
// failing at once with ErrOwned if another process holds it. The kernel
// releases the lock when the process exits, however it exits.
func AcquireRuntimeOwner(path string) (*RuntimeOwner, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// A fresh install has no directory yet; the lock is taken before the
	// database is created in it.
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, errors.New("cannot create administrative directory")
	}
	fd, err := syscall.Open(path+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, errors.New("cannot open administrative ownership lock")
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(fd)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrOwned
		}
		return nil, errors.New("cannot lock administrative database")
	}
	return &RuntimeOwner{f: os.NewFile(uintptr(fd), "administrative-ownership-lock")}, nil
}

// Release gives up ownership.
func (o *RuntimeOwner) Release() error { return o.f.Close() }
