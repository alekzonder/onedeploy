package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	st.addDrained("b", "a", "gone", "a")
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
    "a",
    "b"
  ]
}
`
	if string(data) != want {
		t.Fatalf("state.json:\n%s", data)
	}
	got, err := readState(dir)
	if err != nil || *got.Completed != *st.Completed || *got.Target != *st.Target || !got.drained("a") || got.drained("gone") {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestStateUnreadableIsAnError(t *testing.T) {
	for _, text := range []string{
		`{`,
		`{"format": 1, "drained": [], "extra": 1}`,
		`{"format": 2, "drained": []}`,
		`{"format": 1, "completed": {"hash": "", "compose": "x"}}`,
	} {
		dir := t.TempDir()
		touch(t, filepath.Join(dir, stateFile), text)
		if _, err := readState(dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, stateFile)) {
			t.Errorf("%s: %v", text, err)
		}
	}
}
