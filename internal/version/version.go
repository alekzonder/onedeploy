// Package version holds the build version shared by onedeploy and its bundled modules.
package version

// Version is set at build time with -ldflags "-X ...".
var Version = "dev"

// String returns the build version.
func String() string { return Version }
