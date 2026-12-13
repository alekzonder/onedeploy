package agent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/internal/names"
	"github.com/alekzonder/onedeploy/internal/state"
)

// The local state of the agent, below Paths.State:
//
//	services/<product>/<environment>/<service>/       the module's dir
//	services/<product>/<environment>/<service>.json   serviceFile
//	services/<product>/<environment>/<service>.secrets/<name>/<version>
//	                                                   the value of a secret (0444)
//	tasks/<id>.running                                 a task runs (the task, JSON)
//	tasks/<id>.json                                    a result not yet accepted
//	tasks/<id>.log                                     log lines of it not yet sent
//	tasks/<id>.refused                                 a result the master refused for good
//	journal.log, journal.log.1                         the journal
//	instance                                           the agent's instance id
//
// A slot (a version of a keep_versions service) has the same three paths
// under the name <service>@<slot>.

// serviceFile is <service>.json: which module the service was set up with
// and what was released with success last. PreviousSecrets are the secrets
// of the release that completed before Released: the version files of the
// secrets that neither names are removed.
type serviceFile struct {
	Module          string         `json:"module"`
	Released        *state.Service `json:"released"`
	PreviousSecrets state.Secrets  `json:"previous_secrets,omitempty"`
}

// local is the local state below one directory.
type local struct{ root string }

func (l local) tasksDir() string { return filepath.Join(l.root, "tasks") }

func (l local) pairDir(p api.Pair) string {
	return filepath.Join(l.root, "services", p.Product, p.Environment)
}

// serviceDir is the module's dir of a unit, a service or a slot of it
// (slot "" is the plain service); the names must have been checked.
func (l local) serviceDir(p api.Pair, service, slot string) string {
	return filepath.Join(l.pairDir(p), state.UnitName(service, slot))
}

// secretsDir holds the secret files of a unit, beside its directory:
// <secretsDir>/<name>/<version>.
func (l local) secretsDir(p api.Pair, service, slot string) string {
	return l.serviceDir(p, service, slot) + ".secrets"
}

func (l local) servicePath(p api.Pair, service, slot string) string {
	return l.serviceDir(p, service, slot) + ".json"
}

// init creates the directories the agent needs.
func (l local) init() error {
	for _, d := range []string{l.root, l.tasksDir(), filepath.Join(l.root, "services")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// instance returns the agent's instance id, made once (random) and kept in
// the file instance (0600): it tells the master two hosts that use one name
// and token apart.
func (l local) instance() (string, error) {
	path := filepath.Join(l.root, "instance")
	data, err := os.ReadFile(path)
	if err == nil {
		if id := strings.TrimSpace(string(data)); id != "" {
			return id, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	if err := fsutil.WriteFileAtomic(path, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// readService reads <service>.json (<service>@<slot>.json for a slot); nil, nil when there is none.
func (l local) readService(p api.Pair, service, slot string) (*serviceFile, error) {
	data, err := os.ReadFile(l.servicePath(p, service, slot))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f serviceFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", l.servicePath(p, service, slot), err)
	}
	return &f, nil
}

func (l local) writeService(p api.Pair, service, slot string, f *serviceFile) error {
	if err := os.MkdirAll(l.pairDir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(l.servicePath(p, service, slot), append(data, '\n'), 0o600)
}

// unit is a plain service (slot "") or one slot of a keep_versions service.
type unit struct{ service, slot string }

// units lists the units of a pair that have a json file, every
// <service>.json and <service>@<slot>.json, by service, then slot. A file
// whose service or slot part breaks the naming rule is skipped.
func (l local) units(p api.Pair) ([]unit, error) {
	entries, err := os.ReadDir(l.pairDir(p))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []unit
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		service, slot, hasSlot := strings.Cut(name, "@")
		if names.Check("service", service) != nil || (hasSlot && names.Check("slot", slot) != nil) {
			continue
		}
		out = append(out, unit{service, slot})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].service < out[j].service || (out[i].service == out[j].service && out[i].slot < out[j].slot)
	})
	return out, nil
}

func (l local) markerPath(id int64) string {
	return filepath.Join(l.tasksDir(), strconv.FormatInt(id, 10)+".running")
}

func (l local) resultPath(id int64) string {
	return filepath.Join(l.tasksDir(), strconv.FormatInt(id, 10)+".json")
}

func (l local) refusedPath(id int64) string {
	return filepath.Join(l.tasksDir(), strconv.FormatInt(id, 10)+".refused")
}

// refuse moves a result the master will never take aside, for a person;
// its kept log lines go.
func (l local) refuse(id int64) error {
	if err := removeIfThere(l.logPath(id)); err != nil {
		return err
	}
	return os.Rename(l.resultPath(id), l.refusedPath(id))
}

func (l local) logPath(id int64) string {
	return filepath.Join(l.tasksDir(), strconv.FormatInt(id, 10)+".log")
}

// keptLog is tasks/<id>.log: log lines of a task the master could not take
// while the task ran, sent before its result.
type keptLog struct {
	First int           `json:"first"`
	Lines []api.LogLine `json:"lines"`
}

// storeLog keeps the log lines of a task that could not be sent.
func (l local) storeLog(id int64, first int, lines []api.LogLine) error {
	data, err := json.Marshal(keptLog{First: first, Lines: lines})
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(l.logPath(id), data, 0o600)
}

// readLog reads the kept log lines of a task; nil, nil when there are none.
func (l local) readLog(id int64) (*keptLog, error) {
	data, err := os.ReadFile(l.logPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var k keptLog
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("%s: %w", l.logPath(id), err)
	}
	return &k, nil
}

// hasResult reports whether a result of the task is stored.
func (l local) hasResult(id int64) bool {
	_, err := os.Stat(l.resultPath(id))
	return err == nil
}

// RefusedResults counts the results below the state directory that the
// master refused for good (tasks/<id>.refused); they are kept for a person.
func RefusedResults(stateDir string) (int, error) {
	ids, err := local{root: stateDir}.taskFiles(".refused")
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return len(ids), err
}

// markRunning writes the marker of a task, holding the task, so that a
// restarted agent knows what was interrupted.
func (l local) markRunning(t api.Task) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(l.markerPath(t.ID), data, 0o600)
}

// storeResult writes the result of a task and then removes its marker.
func (l local) storeResult(id int64, r api.TaskResult) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(l.resultPath(id), data, 0o600); err != nil {
		return err
	}
	return removeIfThere(l.markerPath(id))
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// taskFiles lists the ids of the tasks with a file of the suffix, in order.
func (l local) taskFiles(suffix string) ([]int64, error) {
	entries, err := os.ReadDir(l.tasksDir())
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, e := range entries {
		v, ok := strings.CutSuffix(e.Name(), suffix)
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id < 1 {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
	return ids, nil
}

// errInterrupted is the error of the journal line of a release or a remove
// the agent finds interrupted when it starts.
const errInterrupted = "interrupted: " + errRestarted

// recoverTasks turns every task that was running when the agent stopped,
// and has no result, into a failed result; an interrupted release or
// remove is written to the journal as failed.
func (l local) recoverTasks() error {
	running, err := l.taskFiles(".running")
	if err != nil {
		return err
	}
	for _, id := range running {
		if _, err := os.Stat(l.resultPath(id)); err == nil {
			if err := removeIfThere(l.markerPath(id)); err != nil {
				return err
			}
			continue
		}
		l.journalInterrupted(id)
		if err := l.storeResult(id, api.TaskResult{Error: errRestarted}); err != nil {
			return err
		}
	}
	return nil
}

// journalInterrupted writes the journal line of an interrupted release or
// remove, from the task its marker holds; a marker without a readable task
// (an older agent's) writes none.
func (l local) journalInterrupted(id int64) {
	data, err := os.ReadFile(l.markerPath(id))
	if err != nil {
		return
	}
	var t api.Task
	if json.Unmarshal(data, &t) != nil {
		return
	}
	t.Kind = strings.TrimPrefix(t.Kind, "digest-")
	if (t.Kind != "release" && t.Kind != "remove") || checkNames(t) != nil {
		return
	}
	_ = appendJournal(l.root, journalEntry(t, l.releasedBefore(t), api.TaskResult{Error: errInterrupted}))
}

// releasedBefore is the version of the service released with success
// before the task; nil when none or unknown.
func (l local) releasedBefore(t api.Task) *Version {
	if checkNames(t) != nil {
		return nil
	}
	f, err := l.readService(api.Pair{Product: t.Product, Environment: t.Environment}, t.Service, t.Slot)
	if err != nil || f == nil || f.Released == nil {
		return nil
	}
	return &Version{Version: f.Released.Artifact.Version, Revision: f.Released.Artifact.Revision, Modified: f.Released.Artifact.Modified}
}

// readResult reads a stored result.
func (l local) readResult(id int64) (api.TaskResult, error) {
	var r api.TaskResult
	data, err := os.ReadFile(l.resultPath(id))
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("%s: %w", l.resultPath(id), err)
	}
	return r, nil
}
