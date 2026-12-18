//go:build !windows

package home

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// ErrLocked means another instance already holds the home.
var ErrLocked = errors.New("home is in use by another instance")

// Lock takes the exclusive lock of the home (<home>/app.lock) without waiting.
// The lock lasts until release is called or the process ends.
func (h Home) Lock() (release func(), err error) { return h.LockName("app.lock") }

// LockName is Lock for the file <home>/name: locks with different names do not
// exclude each other (the web interface takes web.lock).
func (h Home) LockName(name string) (release func(), err error) {
	if err := h.ensure(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(h.path(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() { f.Close() }, nil // closing drops the flock
}
