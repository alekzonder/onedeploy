//go:build !unix

package module

import (
	"fmt"
	"runtime"
)

// lockDir cannot lock without flock: prepare, release and remove fail.
func lockDir(string, bool) (unlock func(), err error) {
	return nil, fmt.Errorf("locking the service directory is not supported on %s", runtime.GOOS)
}
