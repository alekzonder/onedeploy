//go:build unix

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockDatabase takes the exclusive lock of the master on a database without
// waiting and returns the function that releases it: an flock on
// <db>.lock (created 0600, its directory 0700 when missing). The lock
// belongs to the open file, so it ends with the process however the
// process ends; the file is opened close-on-exec.
func lockDatabase(db string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(db+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another onedeploy server is using %s", db)
		}
		return nil, fmt.Errorf("lock %s: %w", db+".lock", err)
	}
	return func() { _ = f.Close() }, nil
}
