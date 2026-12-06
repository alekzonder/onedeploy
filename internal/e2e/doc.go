// Package e2e holds the end-to-end test of onedeploy: a master, its agents
// and the client commands, all run through cli.ExecuteContext and talking
// real HTTP on loopback, with the fake module of internal/testmods doing the
// deployments. Further tests run automation, make releases from the images
// in a fake registry (internal/registry/registrytest) and the builder's
// reports, follow secrets from a fake OpenBao, and run the versions of a
// keep_versions service side by side (TestE2EVersionsSideBySide). It has
// no code of its own.
package e2e
