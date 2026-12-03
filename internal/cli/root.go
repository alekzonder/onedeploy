// Package cli implements the onedeploy command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

// Exit codes of onedeploy.
const (
	exitOK     = 0
	exitFailed = 1 // the operation failed
	exitUsage  = 2 // bad usage or configuration
)

// exitError is returned by a command to end the process with a given code.
// An empty message means the command already reported the problem.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

const rootLong = `onedeploy rolls out artifacts built by onebuilder to servers, by product
and environment, keeps a record of what is deployed where, and can roll back.
The actual deployment is done by modules, executables that know one kind of
target (docker, ...).

Exit codes:
  0  done
  1  the operation failed
  2  bad arguments or configuration`

// app carries the state shared by all commands of one invocation.
type app struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	// started is set once a command's own code runs; an error before that
	// comes from parsing the command line.
	started bool

	// flags are the root's flags of the client commands.
	flags clientFlags
}

// Execute runs onedeploy with the given arguments and returns the exit code.
// SIGINT and SIGTERM end the context of the command.
func Execute(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return executeContext(ctx, args, stdin, stdout, stderr)
}

// ExecuteContext is Execute with the context of the command given instead
// of one that signals end: the command runs until ctx ends. Tests use it to
// run a master and agents side by side and stop them.
func ExecuteContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return executeContext(ctx, args, stdin, stdout, stderr)
}

// executeContext is Execute with the context of the command given.
func executeContext(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &app{stdin: stdin, stdout: stdout, stderr: stderr}
	root := a.rootCmd()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return exitOK
	}
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.msg != "" {
			fmt.Fprintf(stderr, "onedeploy: %s\n", ee.msg)
		}
		return ee.code
	}
	fmt.Fprintf(stderr, "onedeploy: %v\n", err)
	if !a.started {
		a.printHelp(root, args)
		return exitUsage
	}
	return exitFailed
}

// printHelp writes the full help of the command the arguments name to stderr.
func (a *app) printHelp(root *cobra.Command, args []string) {
	cmd, _, err := root.Find(args)
	if err != nil || cmd == nil {
		cmd = root
	}
	cmd.SetOut(a.stderr)
	_ = cmd.Help()
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "onedeploy",
		Short:         "Roll out artifacts to servers by product and environment",
		Long:          rootLong,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(*cobra.Command, []string) {
			a.started = true
		},
	}
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return fmt.Errorf("%w\nSee '%s --help'", err, cmd.CommandPath())
	})
	root.AddCommand(a.versionCmd())
	root.AddCommand(a.validateCmd())
	root.AddCommand(a.moduleCmd())
	root.AddCommand(a.serverCmd())
	root.AddCommand(a.agentCmd())
	a.addClientFlags(root)
	root.AddCommand(a.releaseCmd(), a.releasesCmd(), a.stateCmd(), a.historyCmd(),
		a.planCmd(), a.plansCmd(), a.statusCmd(), a.agentsCmd(), a.applyCmd(), a.logsCmd(), a.deploymentsCmd(),
		a.rollbackCmd(), a.retryCmd(), a.auditCmd(), a.pinCmd(), a.unpinCmd(), a.pinsCmd(), a.holdCmd(), a.resumeCmd())
	return root
}
