package testmods

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// FakeOnenotify is the directory of the fake onenotify, a shell script
// named onenotify: put it first in PATH and set FAKE_ONENOTIFY_DIR to a
// directory of the test. It records every call there (see
// OnenotifyCalls); files in that directory change what it does: "exit"
// (the exit code), "stderr" (what it prints on stderr), "sleep" (seconds
// it waits first).
func FakeOnenotify() string { return filepath.Join(root(), "internal", "testmods", "fakeonenotify") }

// OnenotifyCall is one call of the fake onenotify.
type OnenotifyCall struct {
	Args  []string
	Stdin string
}

// OnenotifyCalls reads the calls the fake onenotify recorded in dir, in
// order; none when it was not called.
func OnenotifyCalls(dir string) ([]OnenotifyCall, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "calls"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	var out []OnenotifyCall
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(dir, "calls", n))
		if err != nil {
			return nil, err
		}
		head, stdin, _ := strings.Cut("\n"+string(data), "\nstdin:\n")
		var c OnenotifyCall
		for _, line := range strings.Split(head, "\n") {
			if a, ok := strings.CutPrefix(line, "arg: "); ok {
				c.Args = append(c.Args, a)
			}
		}
		c.Stdin = stdin
		out = append(out, c)
	}
	return out, nil
}
