package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// killGrace is how long a module may overrun its timeout before onedeploy
// kills it: the module's own cancel path needs seconds to stop what it
// runs and to say what serves. A variable for tests.
var killGrace = 10 * time.Second

// answerLimit caps the size of anything a module prints on stdout.
const answerLimit = 4 << 20

var errTooLarge = errors.New("output too large")

// limitedBuffer keeps at most max bytes and remembers an overflow.
type limitedBuffer struct {
	buf      bytes.Buffer // not embedded: its ReadFrom would bypass the limit
	max      int64
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.buf.Len()+len(p)) > b.max {
		b.overflow = true
		return 0, errTooLarge
	}
	return b.buf.Write(p)
}

// outcome says how a module process ended.
type outcome int

const (
	finished    outcome = iota // the process exited by itself; err holds its exit status
	timedOut                   // killed because it exceeded its time limit
	interrupted                // killed because onedeploy itself is stopping
)

// run starts one module process and waits for it. The process gets its own
// process group; on timeout or interruption the whole group is killed, so
// nothing the module started survives or keeps a pipe open. limit 0 is none.
func run(ctx context.Context, path, arg string, env []string, stdin []byte, stdout, stderr io.Writer, limit time.Duration) (outcome, error) {
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if limit > 0 {
		runCtx, cancel = context.WithTimeout(ctx, limit)
	}
	defer cancel()

	cmd := exec.CommandContext(runCtx, path, arg)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if env != nil {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second

	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return interrupted, ctx.Err()
	case runCtx.Err() != nil:
		return timedOut, runCtx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// The module exited with 0 but something it started still holds
		// its stdout. Its answer is complete: use it.
		err = nil
	}
	return finished, err
}

// ErrInterrupted means onedeploy was told to stop while a module was running.
var ErrInterrupted = errors.New("interrupted")

// Call is what a request to a module needs besides the request itself.
type Call struct {
	// Log receives the module's stderr as it is produced.
	Log io.Writer
	// Env is the module's environment, "KEY=value"; nil: the caller's.
	Env []string
	// Timeout of the process; 0: none. The request's timeout_ms is set from it.
	Timeout time.Duration
}

// call sends one request and decodes the answer into resp. An error means
// the module itself misbehaved: not started, crash, timeout, invalid output.
func call(ctx context.Context, info *Info, cmd string, req module.Request, resp any, c Call) error {
	if err := info.CompatError(); err != nil {
		return err
	}
	if req.Artifact.Digest != "" && !info.Digests {
		return fmt.Errorf("module %q does not support image digests", info.Name)
	}
	req.Protocol = info.Protocol
	req.TimeoutMS = c.Timeout.Milliseconds()
	input, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("cannot encode request: %w", err)
	}
	log := c.Log
	if log == nil {
		log = io.Discard
	}
	var limit time.Duration
	if c.Timeout > 0 {
		limit = c.Timeout + killGrace
	}
	stdout := &limitedBuffer{max: answerLimit}
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	how, err := run(ctx, info.Path, cmd, env, input, stdout, log, limit)
	switch {
	case how == interrupted:
		return fmt.Errorf("module %q: %w", info.Name, ErrInterrupted)
	case how == timedOut:
		return fmt.Errorf("module %q timed out after %s", info.Name, c.Timeout)
	case stdout.overflow:
		return fmt.Errorf("module %q: output too large (limit %d bytes)", info.Name, stdout.max)
	case err != nil:
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return fmt.Errorf("module %q %s failed with exit code %d", info.Name, cmd, exitErr.ExitCode())
		}
		return fmt.Errorf("module %q could not be started: %w", info.Name, err)
	}
	if err := json.Unmarshal(stdout.buf.Bytes(), resp); err != nil {
		return fmt.Errorf("module %q returned invalid JSON: %w", info.Name, err)
	}
	return nil
}

// Check asks the module whether the artifact exists and what it is.
func Check(ctx context.Context, i *Info, req module.Request, c Call) (*module.CheckResponse, error) {
	var resp module.CheckResponse
	if err := call(ctx, i, "check", req, &resp, c); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Prepare asks the module to get everything ready for a release.
func Prepare(ctx context.Context, i *Info, req module.Request, c Call) (*module.Response, error) {
	return simple(ctx, i, "prepare", req, c)
}

// Release asks the module to switch the service to the artifact.
func Release(ctx context.Context, i *Info, req module.Request, c Call) (*module.Response, error) {
	return simple(ctx, i, "release", req, c)
}

// Remove asks the module to remove the service.
func Remove(ctx context.Context, i *Info, req module.Request, c Call) (*module.Response, error) {
	return simple(ctx, i, "remove", req, c)
}

func simple(ctx context.Context, i *Info, cmd string, req module.Request, c Call) (*module.Response, error) {
	var resp module.Response
	if err := call(ctx, i, cmd, req, &resp, c); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Status asks the module what runs now.
func Status(ctx context.Context, i *Info, req module.Request, c Call) (*module.StatusResponse, error) {
	var resp module.StatusResponse
	if err := call(ctx, i, "status", req, &resp, c); err != nil {
		return nil, err
	}
	return &resp, nil
}

// describe runs "<path> describe" and returns the module's description.
func describe(ctx context.Context, path string) (*Info, error) {
	stdout := &limitedBuffer{max: answerLimit}
	how, err := run(ctx, path, "describe", nil, nil, stdout, io.Discard, describeTimeout)
	switch {
	case how == interrupted:
		return nil, fmt.Errorf("%s describe: %w", path, ErrInterrupted)
	case how == timedOut:
		return nil, fmt.Errorf("%s describe: no answer within %s", path, describeTimeout)
	case stdout.overflow:
		return nil, fmt.Errorf("%s describe: output too large", path)
	case err != nil:
		return nil, fmt.Errorf("%s describe: %w", path, err)
	}
	info := &Info{Path: path}
	if err := json.Unmarshal(stdout.buf.Bytes(), &info.Description); err != nil {
		return nil, fmt.Errorf("%s describe: invalid JSON: %w", path, err)
	}
	if info.Name == "" || info.Protocol == 0 {
		return nil, fmt.Errorf("%s describe: name and protocol are required", path)
	}
	return info, nil
}
