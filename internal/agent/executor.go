package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alekzonder/onedeploy/pkg/module"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/modules"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/state"
)

// The errors of tasks the agent could not finish.
const (
	errRestarted = "the agent restarted during the task"
	errStopped   = "the agent was stopped during the task"
)

// The limits of the log of a task.
const (
	maxLine    = 8 << 10 // a longer line is cut
	maxPending = 1000    // lines kept while the master cannot be reached
	batchLines = 50      // a batch is sent when this many lines wait
)

// maxErrorText bounds the error of a result, so that a module's huge error
// cannot make the result too large to deliver.
const maxErrorText = 16 << 10

// maxResultJSON bounds the JSON of a result: a larger one (a module's huge
// check or status answer) could not be delivered.
const maxResultJSON = 1 << 20

// boundResult replaces a result whose JSON is larger than maxResultJSON by a
// failed one that says so.
func boundResult(r api.TaskResult) api.TaskResult {
	data, err := json.Marshal(r)
	if err == nil && len(data) <= maxResultJSON {
		return r
	}
	return api.TaskResult{Changed: r.Changed, Error: fmt.Sprintf("the module's answer is too large (%d bytes)", len(data))}
}

// logTimeout bounds one post of a log batch: ending a task does not wait
// long for a master that hangs.
const logTimeout = 5 * time.Second

// cutError keeps the first maxErrorText bytes of an error (whole runes) and
// says how much was cut.
func cutError(s string) string {
	if len(s) <= maxErrorText {
		return s
	}
	n := maxErrorText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return fmt.Sprintf("%s [cut: %d more bytes]", s[:n], len(s)-n)
}

// execute carries out one task and returns its result; the module's stderr
// goes to logw. A release or a remove is written to the journal.
func (a *Agent) execute(ctx context.Context, t api.Task, logw io.Writer) api.TaskResult {
	if strings.HasPrefix(t.Kind, "digest-") {
		return api.TaskResult{Error: "a digest task requires an artifact digest"}
	}
	if t.Instance != "" && t.Instance != a.instance {
		return api.TaskResult{Error: "the agent instance is not the approved one"}
	}
	from := a.local.releasedBefore(t)
	res, err := a.do(ctx, t, logw)
	switch {
	case err == nil:
		res.OK = true
	case errors.Is(err, modules.ErrInterrupted) || (ctx.Err() != nil && errors.Is(err, ctx.Err())):
		res = api.TaskResult{Error: errStopped}
	default:
		res.OK, res.Error = false, cutError(err.Error())
	}
	if t.Kind == "release" || t.Kind == "remove" {
		a.journal(t, from, res)
	}
	return res
}

func (a *Agent) journal(t api.Task, from *Version, res api.TaskResult) {
	if err := appendJournal(a.cfg.Paths.State, journalEntry(t, from, res)); err != nil {
		a.log.Error("cannot write the journal", "error", err)
	}
}

// journalEntry is the journal line of a release or a remove that ended
// with the result.
func journalEntry(t api.Task, from *Version, res api.TaskResult) JournalEntry {
	e := JournalEntry{
		Time: time.Now().UTC(), Product: t.Product, Environment: t.Environment, Service: t.Service, Slot: t.Slot,
		Action: t.Kind, From: from, OK: res.OK, Error: res.Error, Deployment: t.DeploymentID,
	}
	if t.Spec != nil && t.Kind == "release" {
		e.To = &Version{Version: t.Spec.Artifact.Version, Revision: t.Spec.Artifact.Revision, Modified: t.Spec.Artifact.Modified}
	}
	return e
}

func checkNames(t api.Task) error {
	for _, n := range [][2]string{{"product", t.Product}, {"environment", t.Environment}, {"service", t.Service}} {
		if err := names.Check(n[0], n[1]); err != nil {
			return err
		}
	}
	if t.Slot != "" {
		return names.Check("slot", t.Slot)
	}
	return nil
}

// do runs the task; an error says why it failed, the result carries what
// the module answered.
func (a *Agent) do(ctx context.Context, t api.Task, logw io.Writer) (api.TaskResult, error) {
	if err := checkNames(t); err != nil {
		return api.TaskResult{}, err
	}
	pair := api.Pair{Product: t.Product, Environment: t.Environment}
	if !slices.Contains(a.cfg.Serves, pair) {
		return api.TaskResult{}, fmt.Errorf("this agent does not serve %s/%s", t.Product, t.Environment)
	}
	if err := os.MkdirAll(a.local.pairDir(pair), 0o700); err != nil {
		return api.TaskResult{}, err
	}
	call := modules.Call{Log: logw, Timeout: time.Duration(t.TimeoutMS) * time.Millisecond}
	switch t.Kind {
	case "check", "prepare", "release", "status":
		if t.Spec == nil {
			return api.TaskResult{}, fmt.Errorf("a %s task needs a spec", t.Kind)
		}
		return a.withSpec(ctx, t, pair, call)
	case "remove":
		return a.remove(ctx, t, pair, call)
	}
	return api.TaskResult{}, fmt.Errorf("unknown task kind %q", t.Kind)
}

// withSpec runs check, prepare, release or status with the task's spec.
func (a *Agent) withSpec(ctx context.Context, t api.Task, pair api.Pair, call modules.Call) (api.TaskResult, error) {
	f, err := a.local.readService(pair, t.Service, t.Slot)
	if err != nil {
		return api.TaskResult{}, err
	}
	changes := t.Kind == "prepare" || t.Kind == "release"
	if (changes || t.Instance != "") && f != nil && f.Module != t.Spec.Module {
		return api.TaskResult{}, fmt.Errorf("service %s was set up with module %q; remove it before using module %q",
			t.Service, f.Module, t.Spec.Module)
	}
	info, err := a.loadModule(ctx, t.Spec.Module)
	if err != nil {
		return api.TaskResult{}, err
	}
	if err := refuseSlot(info, t.Service, t.Slot, t.Spec.Module); err != nil {
		return api.TaskResult{}, err
	}
	req, err := a.request(pair, t.Service, t.Slot, t.Spec)
	if err != nil {
		return api.TaskResult{}, err
	}
	if err := guardRequest(&req, info, t, f, changes); err != nil {
		return api.TaskResult{}, err
	}
	if changes {
		if err := a.deliverSecrets(ctx, t, a.local.secretsDir(pair, t.Service, t.Slot)); err != nil {
			return api.TaskResult{}, err
		}
	}
	switch t.Kind {
	case "check":
		resp, err := modules.Check(ctx, info, req, call)
		if err != nil {
			return api.TaskResult{}, err
		}
		return api.TaskResult{Check: resp}, moduleError(resp.Error)
	case "status":
		resp, err := modules.Status(ctx, info, req, call)
		if err != nil {
			return api.TaskResult{}, err
		}
		res := api.TaskResult{Status: resp}
		if f != nil {
			res.Recorded = true
			res.Released = f.Released
		}
		return res, moduleError(resp.Error)
	}
	if f == nil {
		f = &serviceFile{Module: t.Spec.Module}
		if err := a.local.writeService(pair, t.Service, t.Slot, f); err != nil {
			return api.TaskResult{}, err
		}
	}
	if err := os.MkdirAll(req.Dir, 0o700); err != nil {
		return api.TaskResult{}, err
	}
	if t.Kind == "prepare" {
		resp, err := modules.Prepare(ctx, info, req, call)
		if err != nil {
			return api.TaskResult{}, err
		}
		return api.TaskResult{Changed: resp.Changed}, moduleError(resp.Error)
	}
	return a.release(ctx, t, pair, f, info, req, call)
}

func (a *Agent) release(ctx context.Context, t api.Task, pair api.Pair, f *serviceFile, info *modules.Info,
	req module.Request, call modules.Call) (api.TaskResult, error) {
	resp, err := modules.Release(ctx, info, req, call)
	if err != nil {
		return api.TaskResult{}, err
	}
	res := api.TaskResult{Changed: resp.Changed}
	if resp.Error != nil {
		res.Serves = resp.Serves
		return res, moduleError(resp.Error)
	}
	res.ConfigHash = resp.ConfigHash
	// The secrets of the release before stay while it is the previous
	// one; a release of what was released already changes nothing.
	switch {
	case f.Released == nil:
		f.PreviousSecrets = nil
	case !f.Released.SameRelease(*t.Spec):
		f.PreviousSecrets = f.Released.Secrets
	}
	f.Released = t.Spec
	if err := a.local.writeService(pair, t.Service, t.Slot, f); err != nil {
		return res, fmt.Errorf("the release succeeded but the agent could not record it: %w", err)
	}
	if err := pruneSecrets(a.local.secretsDir(pair, t.Service, t.Slot), f.Released.Secrets, f.PreviousSecrets); err != nil {
		a.log.Warn("cannot remove the secret files no release needs", "service", t.Product+"/"+t.Environment+"/"+state.UnitName(t.Service, t.Slot), "error", err)
	}
	return res, nil
}

// remove asks the module of <service>.json to remove the service, then
// deletes the file, the directory and the secret files. Without the file
// there is nothing to ask: only the directories are deleted.
func (a *Agent) remove(ctx context.Context, t api.Task, pair api.Pair, call modules.Call) (api.TaskResult, error) {
	dir := a.local.serviceDir(pair, t.Service, t.Slot)
	f, err := a.local.readService(pair, t.Service, t.Slot)
	if err != nil {
		return api.TaskResult{}, err
	}
	if t.Instance != "" {
		if f == nil {
			return api.TaskResult{}, nil
		}
		if f.Module != t.Module || !matchesRecord(f.Released, t.From) {
			return api.TaskResult{}, fmt.Errorf("the service is not the one approved for removal")
		}
	}
	if f == nil {
		_, statErr := os.Stat(dir)
		if err := os.RemoveAll(dir); err != nil {
			return api.TaskResult{}, err
		}
		if err := os.RemoveAll(a.local.secretsDir(pair, t.Service, t.Slot)); err != nil {
			return api.TaskResult{}, err
		}
		return api.TaskResult{Changed: statErr == nil}, nil
	}
	info, err := a.loadModule(ctx, f.Module)
	if err != nil {
		return api.TaskResult{}, err
	}
	if err := refuseSlot(info, t.Service, t.Slot, f.Module); err != nil {
		return api.TaskResult{}, err
	}
	s := t.Spec
	if s == nil {
		s = f.Released
	}
	req, err := a.request(pair, t.Service, t.Slot, s)
	if err != nil {
		return api.TaskResult{}, err
	}
	if err := guardRequest(&req, info, t, f, false); err != nil {
		return api.TaskResult{}, err
	}
	// A failed first release and a prepare-only service both lack a release
	// record. Only the empty service can safely be cleaned up.
	if t.Instance != "" && f.Released == nil {
		status, err := modules.Status(ctx, info, req, call)
		if err != nil {
			return api.TaskResult{}, err
		}
		if !status.Absent() {
			return api.TaskResult{}, errors.New("cannot confirm the unfinished target was approved for removal")
		}
	}
	resp, err := modules.Remove(ctx, info, req, call)
	if err != nil {
		return api.TaskResult{}, err
	}
	res := api.TaskResult{Changed: resp.Changed}
	if resp.Error != nil {
		return res, moduleError(resp.Error)
	}
	if err := os.RemoveAll(dir); err != nil {
		return res, err
	}
	if err := os.RemoveAll(a.local.secretsDir(pair, t.Service, t.Slot)); err != nil {
		return res, err
	}
	return res, removeIfThere(a.local.servicePath(pair, t.Service, t.Slot))
}

// refuseSlot refuses a task for a slot when the module does not run slots: it
// would see the slot's service as the plain one.
func refuseSlot(info *modules.Info, service, slot, module string) error {
	if slot != "" && !info.Slots {
		return fmt.Errorf("service %s: module %s does not run several versions of a service (keep_versions)", service, module)
	}
	return nil
}

func moduleError(e *module.Error) error {
	if e == nil {
		return nil
	}
	return errors.New(e.Message)
}

// loadModule finds a usable module of the name.
func (a *Agent) loadModule(ctx context.Context, name string) (*modules.Info, error) {
	info, err := modules.Load(ctx, a.cfg.Paths.Modules, name)
	if errors.Is(err, modules.ErrNotInstalled) {
		return nil, fmt.Errorf("module %q is not installed", name)
	}
	return info, err
}

// request is the module request about a service; without a spec it carries
// only the names and the directory. A spec with secrets gives every command
// the same secrets directory and versions, so that a status is converged
// exactly when the release of the same spec completed.
func (a *Agent) request(pair api.Pair, service, slot string, s *state.Service) (module.Request, error) {
	req := module.Request{
		Product: pair.Product, Environment: pair.Environment, Service: service, Slot: slot,
		Dir: a.local.serviceDir(pair, service, slot),
	}
	if s == nil {
		return req, nil
	}
	if len(s.Secrets) > 0 {
		if err := checkSecrets(s.Secrets); err != nil {
			return req, err
		}
		req.SecretsDir = a.local.secretsDir(pair, service, slot)
		req.Secrets = maps.Clone(s.Secrets)
	}
	p, err := json.Marshal(s.Params)
	if err != nil {
		return req, fmt.Errorf("params of service %s: %w", service, err)
	}
	req.Artifact = module.Artifact{Ref: s.Artifact.Ref, Version: s.Artifact.Version, Revision: s.Artifact.Revision, Digest: s.Artifact.Digest}
	req.Params = p
	return req, nil
}

// logBuffer collects the module's stderr as lines, each with the time it
// arrived and its number within the task (from 1), until they are sent.
type logBuffer struct {
	mu      sync.Mutex
	lines   []api.LogLine
	first   int    // the number of lines[0]; the next number when empty
	dropped int    // lines dropped because maxPending were waiting
	partial []byte // the line being written
	cut     bool   // the line being written was cut: the rest is skipped
	full    chan struct{}
}

func newLogBuffer() *logBuffer { return &logBuffer{first: 1, full: make(chan struct{}, 1)} }

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if !b.cut {
			if room := maxLine - len(b.partial); len(chunk) > room {
				b.partial, b.cut = append(b.partial, chunk[:room]...), true
			} else {
				b.partial = append(b.partial, chunk...)
			}
		}
		if i < 0 {
			break
		}
		b.addLocked()
		p = p[i+1:]
	}
	return n, nil
}

// end takes a last line without a line break.
func (b *logBuffer) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.partial) > 0 || b.cut {
		b.addLocked()
	}
}

func (b *logBuffer) addLocked() {
	text := strings.TrimSuffix(string(b.partial), "\r")
	if b.cut {
		text = strings.ToValidUTF8(text, "") // a rune may have been cut
	}
	b.lines = append(b.lines, api.LogLine{Time: time.Now().UTC(), Text: text})
	b.partial, b.cut = b.partial[:0], false
	b.trimLocked()
	if len(b.lines) >= batchLines {
		select {
		case b.full <- struct{}{}:
		default:
		}
	}
}

// trimLocked drops the oldest lines beyond maxPending.
func (b *logBuffer) trimLocked() {
	if over := len(b.lines) - maxPending; over > 0 {
		b.lines = slices.Clone(b.lines[over:])
		b.first += over
		b.dropped += over
	}
}

// take removes up to max lines to send, preceded by a line that says how
// many were dropped, if any were: that line takes the number of the last
// line dropped. first is the number of the batch's first line. putBack
// returns the lines when the sending failed; when lines were dropped
// meanwhile (the buffer filled up), the batch is dropped too, being older,
// and counted.
func (b *logBuffer) take(max int) (batch []api.LogLine, first int, putBack func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	dropped := b.dropped
	b.dropped = 0
	first = b.first
	if dropped > 0 {
		batch = append(batch, api.LogLine{Time: time.Now().UTC(),
			Text: fmt.Sprintf("%d earlier lines of the log were dropped: the master could not be reached", dropped)})
		first--
	}
	k := min(len(b.lines), max-len(batch))
	taken := slices.Clone(b.lines[:k])
	b.lines = b.lines[k:]
	b.first += k
	after := b.first
	batch = append(batch, taken...)
	return batch, first, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.first != after { // lines after the batch were dropped
			b.dropped += dropped + k
			return
		}
		b.lines = append(taken, b.lines...)
		b.first -= k
		b.dropped += dropped
		b.trimLocked()
	}
}

// takeAll removes every line that waits, as take does.
func (b *logBuffer) takeAll() ([]api.LogLine, int) {
	batch, first, _ := b.take(maxPending + 1)
	return batch, first
}

// streamLog sends the buffer's lines to the master until stop is called:
// every logFlush or when batchLines wait, and an empty batch when nothing
// was sent for a heartbeat, so that the master sees the agent alive. stop
// sends what is left, waiting at most stopWait.
func (a *Agent) streamLog(ctx context.Context, id int64, buf *logBuffer) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		flush := time.NewTicker(a.logFlush)
		defer flush.Stop()
		alive := time.NewTimer(a.heartbeat)
		defer alive.Stop()
		for {
			sent := false
			select {
			case <-done:
				return
			case <-flush.C:
				sent = a.flushLog(ctx, id, buf)
			case <-buf.full:
				sent = a.flushLog(ctx, id, buf)
			case <-alive.C:
				sent = a.flushLog(ctx, id, buf) || a.postLog(ctx, id, 0, nil) == nil
				if !sent {
					alive.Reset(a.heartbeat)
				}
			}
			if sent {
				alive.Reset(a.heartbeat)
			}
		}
	}()
	return func() {
		close(done)
		<-finished
		buf.end()
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.stopWait)
		defer cancel()
		a.flushLog(fctx, id, buf)
	}
}

// flushLog sends every waiting line, in batches; it reports whether a
// batch was accepted. A failed batch stays in the buffer for the next try;
// one the master refuses because the task has ended is dropped.
func (a *Agent) flushLog(ctx context.Context, id int64, buf *logBuffer) bool {
	sent := false
	for {
		batch, first, putBack := buf.take(batchLines)
		if len(batch) == 0 {
			return sent
		}
		err := a.postLog(ctx, id, first, batch)
		switch {
		case taskEnded(err):
			a.log.Debug("the task has ended on the master; its log lines are dropped", "task", id, "lines", len(batch))
		case err != nil:
			putBack()
			a.log.Debug("cannot send the log of the task; it is kept for the next try", "task", id, "error", err)
			return sent
		default:
			sent = true
		}
	}
}

// taskEnded reports whether the master refused log lines because their
// task has ended.
func taskEnded(err error) bool {
	var ce *client.Error
	return errors.As(err, &ce) && ce.Status == 409 && ce.Reason == api.ReasonTaskEnded
}

func (a *Agent) postLog(ctx context.Context, id int64, first int, lines []api.LogLine) error {
	if lines == nil {
		lines = []api.LogLine{}
	}
	ctx, cancel := context.WithTimeout(ctx, logTimeout)
	defer cancel()
	return a.c.Do(ctx, "POST", fmt.Sprintf("/api/v1/agent/tasks/%d/log", id), api.LogBatch{First: first, Lines: lines}, nil)
}

// deliverLog sends the log lines kept with a stored result (those the
// master could not take while the task ran), in batches, and then deletes
// them. A refusal that sending again will not change drops them.
func (a *Agent) deliverLog(ctx context.Context, id int64) error {
	kept, err := a.local.readLog(id)
	if err != nil || kept == nil {
		if err != nil {
			a.log.Error("an unreadable kept log is dropped", "task", id, "error", err)
		}
		return removeIfThere(a.local.logPath(id))
	}
	for i := 0; i < len(kept.Lines); i += batchLines {
		batch := kept.Lines[i:min(i+batchLines, len(kept.Lines))]
		err := a.postLog(ctx, id, kept.First+i, batch)
		if taskEnded(err) || refusedForGood(err) {
			a.log.Warn("the master refused the kept log of the task; it is dropped", "task", id, "error", err)
			break
		}
		if err != nil {
			return err
		}
	}
	return removeIfThere(a.local.logPath(id))
}

func matchesRecord(got, want *state.Service) bool {
	if got == nil || want == nil {
		return got == want
	}
	return got.SameRelease(*want) && got.Artifact.Digest == want.Artifact.Digest
}

func guardRequest(req *module.Request, info *modules.Info, t api.Task, f *serviceFile, changes bool) error {
	if req.Artifact.Digest != "" && !info.Digests {
		return fmt.Errorf("module %q does not support image digests", info.Name)
	}
	if t.Instance == "" {
		return nil
	}
	if info.Name == "docker" && !info.Guarded {
		return fmt.Errorf("upgrade the docker module to verify container ownership")
	}
	req.Guarded = info.Guarded
	if changes && f != nil && f.Released != nil && !matchesRecord(f.Released, t.From) && !matchesRecord(f.Released, t.Spec) {
		return fmt.Errorf("the recorded release changed; build a new plan")
	}
	return nil
}
