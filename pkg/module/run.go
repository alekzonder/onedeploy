package module

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// Module is a complete module: its description and its commands. A command
// left nil is not supported and exits with code 2.
type Module struct {
	Description Description
	Check       func(ctx context.Context, req Request, log io.Writer) CheckResponse
	Prepare     func(ctx context.Context, req Request, log io.Writer) Response
	Release     func(ctx context.Context, req Request, log io.Writer) Response
	Remove      func(ctx context.Context, req Request, log io.Writer) Response
	Status      func(ctx context.Context, req Request, log io.Writer) StatusResponse
}

// Main runs the module with the process arguments and standard streams and
// exits. Call it from func main.
func Main(m Module) {
	os.Exit(Run(m, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// Run executes one module invocation and returns the process exit code. It
// writes nothing to stdout except the JSON answer.
func Run(m Module, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "describe":
		d := m.Description
		d.Protocol = ProtocolVersion
		return writeJSON(stdout, stderr, d)
	case "check":
		if m.Check == nil {
			return unsupported(m, cmd, stderr)
		}
		return serve(m.Description, stdin, stdout, stderr, noLock, m.Check)
	case "prepare":
		if m.Prepare == nil {
			return unsupported(m, cmd, stderr)
		}
		return serve(m.Description, stdin, stdout, stderr, lockCreate, m.Prepare)
	case "release":
		if m.Release == nil {
			return unsupported(m, cmd, stderr)
		}
		return serve(m.Description, stdin, stdout, stderr, lockCreate, m.Release)
	case "remove":
		if m.Remove == nil {
			return unsupported(m, cmd, stderr)
		}
		return serve(m.Description, stdin, stdout, stderr, lockExisting, m.Remove)
	case "status":
		if m.Status == nil {
			return unsupported(m, cmd, stderr)
		}
		return serve(m.Description, stdin, stdout, stderr, noLock, func(ctx context.Context, req Request, log io.Writer) StatusResponse {
			// A release may have outlived its agent. A guarded status must wait
			// for its lock to be free before reporting a stable observation.
			if req.Guarded {
				unlock, err := lockDir(req.Dir, false)
				if err != nil {
					return StatusResponse{Instances: []Instance{}, Error: Errorf("%v", err)}
				}
				defer unlock()
			}
			resp := m.Status(ctx, req, log)
			if resp.Instances == nil {
				resp.Instances = []Instance{} // "no instances", never null
			}
			return resp
		})
	default:
		name := m.Description.Name
		fmt.Fprintf(stderr, "onedeploy-%s is a onedeploy module and is normally started by onedeploy.\n\n"+
			"usage:\n  onedeploy-%s describe   print the module description as JSON\n"+
			"  onedeploy-%s <command>  read a request from stdin, print the answer as JSON\n"+
			"commands: check, prepare, release, remove, status\n",
			name, name, name)
		return 2
	}
}

func unsupported(m Module, cmd string, stderr io.Writer) int {
	fmt.Fprintf(stderr, "%s: command %q is not supported\n", m.Description.Name, cmd)
	return 2
}

// lockMode says whether a command holds the lock of the service directory.
type lockMode int

const (
	noLock       lockMode = iota // check and status: they change nothing
	lockCreate                   // prepare and release: dir is created when missing
	lockExisting                 // remove: without a dir there is nothing to lock
)

// serve reads one request, runs the command and writes its answer. A
// command that changes the service holds the lock of its directory until
// the answer is written; when it cannot take the lock (another process
// holds it), the command does not run and the answer is that error, an
// ordinary module failure with exit code 0.
func serve[R any](d Description, stdin io.Reader, stdout, stderr io.Writer, lock lockMode, fn func(context.Context, Request, io.Writer) R) int {
	var req Request
	if !decode(stdin, stderr, &req) {
		return 2
	}
	if err := checkPaths(req); err != nil {
		fmt.Fprintf(stderr, "invalid request: %v\n", err)
		return 2
	}
	if err := checkSlot(d, req); err != nil {
		fmt.Fprintf(stderr, "invalid request: %v\n", err)
		return 2
	}
	if lock != noLock {
		unlock, err := lockDir(req.Dir, lock == lockCreate)
		if err != nil {
			fmt.Fprintln(stderr, err)
			// Only prepare, release and remove lock: their answer is a Response.
			return writeJSON(stdout, stderr, Response{Error: Errorf("%v", err)})
		}
		defer unlock()
	}
	ctx, cancel := requestContext(req.TimeoutMS)
	defer cancel()
	return writeJSON(stdout, stderr, fn(ctx, req, stderr))
}

// decode reads one request and checks its protocol version. Unknown fields
// are ignored, so a newer core can talk to an older module.
func decode(stdin io.Reader, stderr io.Writer, req *Request) bool {
	if err := json.NewDecoder(stdin).Decode(req); err != nil {
		if errors.Is(err, io.EOF) {
			fmt.Fprintln(stderr, "invalid request: empty input")
		} else {
			fmt.Fprintf(stderr, "invalid request: %v\n", err)
		}
		return false
	}
	if req.Protocol != ProtocolVersion {
		fmt.Fprintf(stderr, "unsupported protocol %d (module speaks protocol %d)\n", req.Protocol, ProtocolVersion)
		return false
	}
	return true
}

// checkPaths requires an absolute dir, and an absolute secrets_dir when
// there are secrets: a module never falls back to its working directory.
func checkPaths(req Request) error {
	if !filepath.IsAbs(req.Dir) {
		return fmt.Errorf("\"dir\" must be an absolute path, got %q", req.Dir)
	}
	if len(req.Secrets) > 0 && !filepath.IsAbs(req.SecretsDir) {
		return fmt.Errorf("\"secrets_dir\" must be an absolute path when there are secrets, got %q", req.SecretsDir)
	}
	return nil
}

// slotRe is the pattern of a slot; the SDK keeps its own copy of the rule
// the core applies, because it imports nothing internal.
var slotRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// checkSlot refuses a malformed slot, and any slot when the module does not
// run several versions of a service: it must never serve one as the plain
// service.
func checkSlot(d Description, req Request) error {
	if req.Slot == "" {
		return nil
	}
	if !d.Slots {
		return fmt.Errorf("module %s does not run several versions of a service: it takes no \"slot\"", d.Name)
	}
	if len(req.Slot) > 40 || !slotRe.MatchString(req.Slot) {
		return fmt.Errorf("\"slot\" must match %s and be at most 40 characters, got %q", slotRe, req.Slot)
	}
	return nil
}

// requestContext is cancelled after the request's timeout and when the
// process is told to stop.
func requestContext(timeoutMS int64) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	if timeoutMS <= 0 {
		return ctx, stop
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	return ctx, func() { cancel(); stop() }
}

// DecodeParams decodes a request's params into v. Unknown keys are errors.
func DecodeParams(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}

func writeJSON(stdout, stderr io.Writer, v any) int {
	if err := json.NewEncoder(stdout).Encode(v); err != nil {
		fmt.Fprintf(stderr, "cannot write response: %v\n", err)
		return 1
	}
	return 0
}
