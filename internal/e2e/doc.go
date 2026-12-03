// Package e2e holds the end-to-end test of onedeploy: a master, three agents
// and the client commands, all run through cli.ExecuteContext and talking
// real HTTP on loopback, with the fake module of internal/testmods doing the
// deployments. It has no code of its own.
package e2e
