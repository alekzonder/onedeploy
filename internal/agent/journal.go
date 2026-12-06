package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// journalMax is the size beyond which journal.log is renamed to
// journal.log.1 before the next line; a variable for tests.
var journalMax int64 = 10 << 20

const journalName = "journal.log"

// Version is a version of an artifact and the commit it was built from.
type Version struct {
	Version  string `json:"version"`
	Revision string `json:"revision,omitempty"`
	Modified bool   `json:"modified,omitempty"` // built from a tree with uncommitted changes
}

// JournalEntry is one line of the journal: a release or a remove the agent
// carried out, successful or not.
type JournalEntry struct {
	Time        time.Time `json:"time"`
	Product     string    `json:"product"`
	Environment string    `json:"environment"`
	Service     string    `json:"service"`
	Slot        string    `json:"slot,omitempty"` // of a keep_versions service
	Action      string    `json:"action"`         // release or remove
	// From is what was released with success before the task; nil when
	// nothing was.
	From *Version `json:"from"`
	// To is the version the task asked for; nil for a remove.
	To         *Version `json:"to"`
	OK         bool     `json:"ok"`
	Error      string   `json:"error,omitempty"`
	Deployment int64    `json:"deployment"`
}

// appendJournal writes one line to <dir>/journal.log, after renaming a
// journal.log larger than journalMax to journal.log.1. The line is one
// write to a file opened for appending, so a reader never sees half of it
// unless the host crashed during the write.
func appendJournal(dir string, e JournalEntry) error {
	path := filepath.Join(dir, journalName)
	if fi, err := os.Stat(path); err == nil && fi.Size() >= journalMax {
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// ReadJournal reads the journal below the state directory, newest first;
// limit 0 is all of it. A missing journal is empty.
func ReadJournal(stateDir string, limit int) ([]JournalEntry, error) {
	var out []JournalEntry
	for _, name := range []string{journalName, journalName + ".1"} {
		entries, err := readJournalFile(filepath.Join(stateDir, name))
		if err != nil {
			return nil, err
		}
		slices.Reverse(entries)
		out = append(out, entries...)
		if limit > 0 && len(out) >= limit {
			return out[:limit], nil
		}
	}
	return out, nil
}

func readJournalFile(path string) ([]JournalEntry, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []JournalEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var e JournalEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("%s:%d: not a journal line: %w", path, n, err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}
