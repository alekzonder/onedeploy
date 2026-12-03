package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// DefaultTimeout bounds one call of onenotify: longer than the 10
// seconds onenotify itself waits for the lock of its spool.
const DefaultTimeout = 15 * time.Second

// stderrKeep is how much of what onenotify prints on stderr is kept.
const stderrKeep = 4096

// maxStderr is how much of what onenotify printed on stderr is logged.
const maxStderr = 400

// Sender hands messages to onenotify:
//
//	<command> [--config=<config>] send --title=<title> --level=<level> --text-file=- [--tag=<tag>]... [--channel=<name>]...
//
// with the text on standard input. Every value is given in the
// --flag=value form, so that none is read as a flag; no shell is involved.
type Sender struct {
	Command, Config string
	Channels, Tags  []string
	// On are the kinds that are sent; nil sends every kind.
	On  map[string]bool
	Log *slog.Logger
	// Timeout bounds one call; zero means DefaultTimeout.
	Timeout time.Duration
}

// Wants reports whether messages of the kind are sent.
func (s *Sender) Wants(kind string) bool { return s.On == nil || s.On[kind] }

// Args are the arguments of onenotify for a message.
func (s *Sender) Args(m Message) []string {
	var args []string
	if s.Config != "" {
		args = append(args, "--config="+s.Config)
	}
	args = append(args, "send", "--title="+m.Title, "--level="+m.Level, "--text-file=-")
	for _, tag := range s.Tags {
		args = append(args, "--tag="+tag)
	}
	for _, ch := range s.Channels {
		args = append(args, "--channel="+ch)
	}
	return args
}

// Send runs onenotify with the message and waits for it, at most
// Timeout. A message that cannot be handed over is a warning in the log
// and nothing more; exit code 1 (queued by onenotify, but a channel did
// not deliver it yet: it goes out with onenotify's next run or lies in its
// failed store) is logged at info.
func (s *Sender) Send(ctx context.Context, m Message) {
	if !s.Wants(m.Kind) {
		return
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Command, s.Args(m)...)
	cmd.Stdin = strings.NewReader(m.Text)
	stderr := &capped{max: stderrKeep}
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if err == nil {
		s.Log.Debug("notification sent", "kind", m.Kind, "title", m.Title)
		return
	}
	log := s.Log.With("kind", m.Kind, "title", m.Title)
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		log.Warn("notification not sent: onenotify did not finish in time", "timeout", timeout.String(),
			"stderr", escape(stderr.String()))
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		log.Info("notification queued by onenotify: a channel did not deliver it yet", "stderr", escape(stderr.String()))
	case errors.As(err, &exit):
		log.Warn("notification not sent: onenotify failed", "error", fmt.Sprintf("exit code %d", exit.ExitCode()),
			"stderr", escape(stderr.String()))
	default:
		log.Warn("notification not sent: cannot start "+s.Command, "error", err.Error())
	}
}

// capped keeps the first max bytes written to it and drops the rest.
type capped struct {
	max int
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) String() string { return c.buf.String() }

// escape cuts what a command printed to maxStderr bytes and writes its
// control characters as Go escapes, so that it stays one log value.
func escape(s string) string {
	s = strings.TrimSpace(s)
	cutOff := false
	if len(s) > maxStderr {
		s, cutOff = strings.ToValidUTF8(s[:maxStderr], ""), true
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	if cutOff {
		b.WriteString("…")
	}
	return b.String()
}

// Queue sends messages one after another in its own goroutine, so that
// whoever posts never waits for onenotify.
type Queue struct {
	s     *Sender
	ch    chan Message
	ctx   context.Context // ends when Close gives up waiting
	abort context.CancelFunc
	done  chan struct{}

	mu      sync.Mutex
	closed  bool
	dropped int
}

// NewQueue starts the goroutine of a queue that holds up to size
// messages; Close stops it.
func NewQueue(s *Sender, size int) *Queue {
	q := &Queue{s: s, ch: make(chan Message, size), done: make(chan struct{})}
	q.ctx, q.abort = context.WithCancel(context.Background())
	go q.run()
	return q
}

// Wants reports whether messages of the kind are sent.
func (q *Queue) Wants(kind string) bool { return q.s.Wants(kind) }

// Post queues a message and returns at once. When the queue is full the
// message is dropped with a warning that counts the drops; after Close it
// is ignored.
func (q *Queue) Post(m Message) {
	if !q.s.Wants(m.Kind) {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		q.s.Log.Debug("notification not sent: the master stops", "kind", m.Kind, "title", m.Title)
		return
	}
	select {
	case q.ch <- m:
	default:
		q.dropped++
		q.s.Log.Warn("notification dropped: too many are waiting", "kind", m.Kind, "title", m.Title, "dropped", q.dropped)
	}
}

func (q *Queue) run() {
	defer close(q.done)
	skipped := 0
	for m := range q.ch {
		if q.ctx.Err() != nil {
			skipped++
			continue
		}
		q.s.Send(q.ctx, m)
	}
	if skipped > 0 {
		q.s.Log.Warn("notifications not sent: the master stops", "count", skipped)
	}
}

// Close stops taking messages and waits until the queued ones are sent,
// at most wait; then the one being sent is stopped and the rest are not
// sent. It may be called more than once.
func (q *Queue) Close(wait time.Duration) {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.ch)
	}
	q.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-q.done:
	case <-t.C:
		q.abort()
		<-q.done
	}
	q.abort()
}
