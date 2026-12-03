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
	// legacyFiles are the files of earlier versions of the module.
	legacyFiles = []string{"compose.yaml", "compose.next.yaml", "compose.prev.yaml", "app.env", "app.env.next", "app.env.prev"}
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
	// Drained is the containers a call drained or began to stop: they do
	// not serve, whatever docker says of their health.
	Drained []string `json:"drained"`
}

// stateRef is one version of the service.
type stateRef struct {
	Hash     string `json:"hash"`
	Compose  string `json:"compose"`
	Replicas int    `json:"replicas,omitempty"`
	Version  string `json:"version,omitempty"`
}

// readState reads state.json of dir; a missing one is a state in which
// nothing completed.
func readState(dir string) (modState, error) {
	path := filepath.Join(dir, stateFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return modState{Format: stateFormat, Drained: []string{}}, nil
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
	for _, r := range []*stateRef{st.Completed, st.Target} {
		if r != nil && (r.Hash == "" || !composeNameRe.MatchString(r.Compose)) {
			return modState{}, fmt.Errorf("%s: a version without a hash or with a bad compose file name", path)
		}
	}
	if st.Drained == nil {
		st.Drained = []string{}
	}
	return st, nil
}

// drained reports whether the container is in Drained.
func (st modState) drained(id string) bool {
	for _, d := range st.Drained {
		if d == id {
			return true
		}
	}
	return false
}

// addDrained adds ids to Drained.
func (st *modState) addDrained(ids ...string) {
	for _, id := range ids {
		if !st.drained(id) {
			st.Drained = append(st.Drained, id)
		}
	}
}

// writeState writes st into dir atomically; Drained keeps only the
// containers of exist (nil keeps all), sorted.
func writeState(dir string, st modState, exist map[string]bool) error {
	kept := []string{}
	for _, id := range st.Drained {
		if exist == nil || exist[id] {
			kept = append(kept, id)
		}
	}
	sort.Strings(kept)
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
	return fsutil.WriteFileAtomic(path, data, 0o644)
}
