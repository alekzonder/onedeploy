package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/state"
)

// The retries of a log being followed when the connection to the master
// is lost: followTries attempts in a row, followPause apart.
var (
	followPause = 2 * time.Second
	followTries = 15
)

// followWait is the wait of each long poll of a log being followed.
const followWait = "30s"

// continuesHint is the error of a command that stops following a
// deployment that goes on.
func continuesHint(id int64) error {
	return &exitError{code: exitFailed, msg: fmt.Sprintf("the deployment continues; follow it with: onedeploy logs %d -f", id)}
}

// deploymentID reads the id of a deployment argument.
func deploymentID(v string) (int64, error) {
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id < 1 {
		return 0, usageErrorf("deployment %q: want a number from 1", v)
	}
	return id, nil
}

func (a *app) logsCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <deployment> [-f]",
		Short: "Show the log of a deployment",
		Long: `Shows the log of a deployment as the master stored it: the lines of the
deployer (each step started, done or failed, and how the deployment ended)
and the output of the modules the agents ran. Each line is

  <time, UTC>  <agent>  <service>  <text>

with the agent and the service only on the lines that have them; a slot
of a service with keep_versions is "<service>@<slot>". The
master keeps the logs for log.max_age (90 days by default) after the
deployment ended; an older log is answered with "the log of deployment
<id> was removed after <max_age>".

With -f the command follows one deployment through all attempts and pauses
until it ends (applied, failed or superseded), as
"onedeploy apply" does. Stopping it (Ctrl-C) stops only the following: the
deployment goes on. A lost connection to the master is retried for a while
from where the log stood.

Flags:
  -f, --follow   follow the log until the deployment finished

` + clientFileHelp + `

Exit codes: 0 ok, 1 the call failed (or following stopped before the end),
2 a usage or configuration error.`,
		Example: "  onedeploy logs 12\n  onedeploy logs 12 -f",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := deploymentID(args[0])
			if err != nil {
				return err
			}
			s, err := a.session(cmd.Context())
			if err != nil {
				return err
			}
			return a.streamLog(s, id, follow)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "follow the log until the deployment finished")
	return cmd
}

// streamLog prints the log of a deployment. Without follow it prints the
// lines there are; with follow it long-polls until the deployment
// finished. While following, an interrupt or a connection lost for good
// ends with the hint that the deployment continues; no line is printed
// twice.
func (a *app) streamLog(s *session, id int64, follow bool) error {
	after, fails := 0, 0
	wait := "0s"
	if follow {
		wait = followWait
	}
	for {
		var l api.DeploymentLog
		err := s.c.Do(s.ctx, http.MethodGet, fmt.Sprintf("/api/v1/deployments/%d/log?after=%d&wait=%s", id, after, wait), nil, &l)
		switch {
		case err == nil:
		case follow && s.ctx.Err() != nil:
			return continuesHint(id)
		case follow && retriable(err):
			if fails++; fails >= followTries {
				a.warn(s.fail(err).Error())
				return continuesHint(id)
			}
			select {
			case <-time.After(followPause):
			case <-s.ctx.Done():
				return continuesHint(id)
			}
			continue
		default:
			return s.fail(err)
		}
		fails = 0
		if l.Removed && len(l.Lines) == 0 && after == 0 {
			outf(a.stdout, "the log of deployment %d was removed after %s\n", id, l.MaxAge)
			return nil
		}
		for _, line := range l.Lines {
			a.printLogLine(line)
			after = line.Seq
		}
		if l.Finished || (!follow && len(l.Lines) == 0) {
			return nil
		}
	}
}

// retriable reports whether a call may succeed again: the master could not
// be reached, or it answered that it cannot serve now.
func retriable(err error) bool {
	var ce *client.Error
	if errors.As(err, &ce) {
		return ce.Status >= 500
	}
	var ue *url.Error
	return errors.As(err, &ue) && !errors.Is(err, context.Canceled)
}

// printLogLine prints a line of a deployment's log, escaped: the time in
// UTC, the agent and the unit when set, the text.
func (a *app) printLogLine(l api.DeploymentLogLine) {
	parts := []string{l.Time.UTC().Format("15:04:05")}
	for _, p := range []string{l.Agent, state.UnitName(l.Service, l.Slot)} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	parts = append(parts, l.Text)
	outf(a.stdout, "%s\n", strings.Join(parts, "  "))
}
