//go:build !unix

package cli

import (
	"fmt"
	"runtime"
)

// lockDatabase cannot lock without flock: the master does not start.
func lockDatabase(string) (unlock func(), err error) {
	return nil, fmt.Errorf("locking the database is not supported on %s", runtime.GOOS)
}
