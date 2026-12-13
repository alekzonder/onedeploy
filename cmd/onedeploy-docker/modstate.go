package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/alekzonder/onedeploy/internal/fsutil"
)

// stateFile is the module's record of a service in its directory.
const stateFile = "state.json"

// stateFormat is the version of state.json.
const stateFormat = 1

// The files of the module in the service's directory. compose.<12 hex of
// the config hash>.yaml and app.<12 hex of the sha256 of the env>.env are
// one pair per version, content-addressed and never renamed; state.json
// says which version completed and which one a release is bringing.
var (
	composeNameRe = regexp.MustCompile(`^compose\.[0-9a-f]{12}\.yaml$`)
	envNameRe     = regexp.MustCompile(`^app\.[0-9a-f]{12}\.env$`)
	envRefRe      = regexp.MustCompile(`app\.[0-9a-f]{12}\.env`)
)

// composeFileName is the compose file of a config hash.
func composeFileName(hash string) string { return "compose." + hash[:min(12, len(hash))] + ".yaml" }

// modState is state.json.
type modState struct {
	Format int `json:"format"`
	// Completed is the last release that finished; nil before the first.
	Completed *stateRef `json:"completed,omitempty"`
	// Target is the release in progress of a hash other than Completed's.
	Target *stateRef `json:"target,omitempty"`
	// Superseded records only containers still present when their target changed.
	Superseded map[string]*stateRef `json:"superseded,omitempty"`
	// Drained is the containers a call drained or began to stop: they do
	// not serve, whatever docker says of their health.
	Drained []drainedEntry `json:"drained"`
}

// drainedEntry is a drained container. At is when its drain command
// returned; an entry without At was written before the command ran, which
// may never have happened.
type drainedEntry struct {
	ID string     `json:"id"`
	At *time.Time `json:"at,omitempty"`
}

// UnmarshalJSON reads an entry strictly: unknown keys and a missing id are
// errors.
func (d *drainedEntry) UnmarshalJSON(b []byte) error {
	type plain drainedEntry
	var p plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	if p.ID == "" {
		return errors.New("a drained entry without an id")
	}
	*d = drainedEntry(p)
	return nil
}

// stateRef is one version of the service.
type stateRef struct {
	ImageID  string `json:"image_id,omitempty"` // set only after a digest-locked release
	Hash     string `json:"hash"`
	Compose  string `json:"compose"`
	Replicas int    `json:"replicas,omitempty"`
	Version  string `json:"version,omitempty"`
	Revision string `json:"revision,omitempty"`
}

// readState reads state.json of dir; a missing one is a state in which
// nothing completed.
func readState(dir string) (modState, error) {
	path := filepath.Join(dir, stateFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return modState{Format: stateFormat, Drained: []drainedEntry{}}, nil
	}
	if err != nil {
		return modState{}, err
	}
	var st modState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return modState{}, fmt.Errorf("%s: cannot read: %w", path, err)
	}
	if st.Format != stateFormat {
		return modState{}, fmt.Errorf("%s: format %d is not %d", path, st.Format, stateFormat)
	}
	refs := []*stateRef{st.Completed, st.Target}
	for id, r := range st.Superseded {
		if id == "" || r == nil {
			return modState{}, fmt.Errorf("%s: invalid superseded container", path)
		}
		refs = append(refs, r)
	}
	for _, r := range refs {
		if r != nil && (r.Hash == "" || !composeNameRe.MatchString(r.Compose)) {
			return modState{}, fmt.Errorf("%s: a version without a hash or with a bad compose file name", path)
		}
	}
	if st.Completed != nil && st.Completed.Replicas < 1 {
		return modState{}, fmt.Errorf("%s: the completed version has no replicas", path)
	}
	if st.Drained == nil {
		st.Drained = []drainedEntry{}
	}
	return st, nil
}

// drained reports whether the container is in Drained.
func (st modState) drained(id string) bool { return st.entry(id) != nil }

// entry is the Drained entry of the container, or nil.
func (st modState) entry(id string) *drainedEntry {
	for i := range st.Drained {
		if st.Drained[i].ID == id {
			return &st.Drained[i]
		}
	}
	return nil
}

// setDrained adds the container to Drained or sets the time of its entry.
func (st *modState) setDrained(id string, at *time.Time) {
	if at != nil {
		t := at.UTC()
		at = &t
	}
	if e := st.entry(id); e != nil {
		e.At = at
		return
	}
	st.Drained = append(st.Drained, drainedEntry{ID: id, At: at})
}

// writeState writes st into dir atomically; Drained keeps only the
// containers of exist (nil keeps all), sorted.
func writeState(dir string, st modState, exist map[string]bool) error {
	kept := []drainedEntry{}
	for _, d := range st.Drained {
		if exist == nil || exist[d.ID] {
			kept = append(kept, d)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].ID < kept[j].ID })
	st.Format, st.Drained = stateFormat, kept
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join(dir, stateFile)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil // the same state: nothing to write
	}
	// Durable: a state.json cut short by a power loss would block every
	// release of the service until someone deletes it.
	return fsutil.WriteFileDurable(path, data, 0o600)
}
