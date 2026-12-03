//go:build unix

package module

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockFile is the file in a service directory whose lock a command that
// changes the service holds.
const lockFile = ".lock"

// lockDir takes the exclusive lock of dir without waiting and returns the
// function that releases it. With create, a missing dir is created 0700;
// without, a missing dir is not locked and unlock does nothing. The lock is
// an flock on <dir>/.lock: it belongs to the open file, so it ends with the
// process however the process ends, and the file is opened close-on-exec,
// so no program the module starts inherits it.
func lockDir(dir string, create bool) (unlock func(), err error) {
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return func() {}, nil
	}
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another process is working on %s", dir)
		}
		return nil, fmt.Errorf("lock %s: %w", filepath.Join(dir, lockFile), err)
	}
	return func() { _ = f.Close() }, nil
}
