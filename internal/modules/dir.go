package modules

import (
	"os"
	"path/filepath"
	"runtime"
)

// DirEnv names the environment variable that overrides the default modules
// directory.
const DirEnv = "ONEDEPLOY_MODULES"

// DefaultDir is where modules live unless a flag or a configuration says
// otherwise: $ONEDEPLOY_MODULES when set, else the platform default.
func DefaultDir() string {
	return dirFor(runtime.GOOS, os.Getenv, os.UserHomeDir)
}

// dirFor is DefaultDir with its inputs given: the variable wins; on Linux
// the directory is the same for every user, where install.sh puts the
// modules; elsewhere it is below the home directory.
func dirFor(goos string, getenv func(string) string, home func() (string, error)) string {
	if dir := getenv(DirEnv); dir != "" {
		return dir
	}
	if goos == "linux" {
		return "/usr/lib/onedeploy/modules"
	}
	h, err := home()
	if err != nil {
		return filepath.Join(".local", "lib", "onedeploy", "modules")
	}
	return filepath.Join(h, ".local", "lib", "onedeploy", "modules")
}
