package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateMissingIsNothingCompleted(t *testing.T) {
	st, err := readState(t.TempDir())
	if err != nil || st.Completed != nil || st.Target != nil || st.Format != stateFormat || st.Drained == nil {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestStateRoundTripAndDrained(t *testing.T) {
	dir := t.TempDir()
	st := modState{
		Completed: &stateRef{Hash: "0123456789abcdef", Compose: "compose.0123456789ab.yaml", Replicas: 2, Version: "14"},
		Target:    &stateRef{Hash: "fedcba9876543210", Compose: "compose.fedcba987654.yaml"},
	}
	at := time.Date(2026, 12, 3, 10, 0, 5, 0, time.FixedZone("MSK", 3*3600))
	st.setDrained("b", nil)
	st.setDrained("a", nil)
	st.setDrained("gone", nil)
	st.setDrained("a", &at)
	if err := writeState(dir, st, map[string]bool{"a": true, "b": true}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, stateFile))
	want := `{
  "format": 1,
  "completed": {
    "hash": "0123456789abcdef",
    "compose": "compose.0123456789ab.yaml",
    "replicas": 2,
    "version": "14"
  },
  "target": {
    "hash": "fedcba9876543210",
    "compose": "compose.fedcba987654.yaml"
  },
  "drained": [
    {
      "id": "a",
      "at": "2026-12-03T07:00:05Z"
    },
    {
      "id": "b"
    }
  ]
}
`
	if string(data) != want {
		t.Fatalf("state.json:\n%s", data)
	}
	got, err := readState(dir)
	if err != nil || *got.Completed != *st.Completed || *got.Target != *st.Target || got.entry("a").At == nil ||
		!got.entry("a").At.Equal(at) || got.entry("b").At != nil || got.drained("gone") {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestStateUnreadableIsAnError(t *testing.T) {
	for _, text := range []string{
		`{`,
		`{"format": 1, "drained": [], "extra": 1}`,
		`{"format": 2, "drained": []}`,
		`{"format": 1, "completed": {"hash": "", "compose": "x"}}`,
		`{"format": 1, "drained": [{"id": "a", "since": "x"}]}`,
		`{"format": 1, "drained": [{"at": "2026-12-03T07:00:05Z"}]}`,
	} {
		dir := t.TempDir()
		touch(t, filepath.Join(dir, stateFile), text)
		if _, err := readState(dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, stateFile)) {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// A drained entry of an earlier state.json is a plain id.
func TestStateReadsPlainDrainedIDs(t *testing.T) {
	dir := t.TempDir()
	touch(t, filepath.Join(dir, stateFile), `{"format": 1, "drained": ["a", {"id": "b", "at": "2026-12-03T07:00:05Z"}]}`)
	st, err := readState(dir)
	if err != nil || st.entry("a") == nil || st.entry("a").At != nil || st.entry("b").At == nil {
		t.Fatalf("%+v %v", st, err)
	}
}

// N3: a completed version without replicas would let a failed release
// remove what serves.
func TestStateRefusesCompletedWithoutReplicas(t *testing.T) {
	for _, text := range []string{
		`{"format": 1, "completed": {"hash": "0123456789abcdef", "compose": "compose.0123456789ab.yaml"}, "drained": []}`,
		`{"format": 1, "completed": {"hash": "0123456789abcdef", "compose": "compose.0123456789ab.yaml", "replicas": 0}, "drained": []}`,
	} {
		dir := t.TempDir()
		touch(t, filepath.Join(dir, stateFile), text)
		if _, err := readState(dir); err == nil || !strings.Contains(err.Error(), "replicas") {
			t.Errorf("%s: %v", text, err)
		}
	}
}
