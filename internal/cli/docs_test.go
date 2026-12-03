package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// docs/cli.md has a section for every command of the tree.
func TestEveryCommandIsInTheCLIPage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	headings := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if h, ok := strings.CutPrefix(line, "### "); ok {
			headings[h] = true
		}
	}
	root := (&app{}).rootCmd()
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	n := 0
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if sub.Hidden || sub.Name() == "help" || sub.Name() == "completion" {
				continue
			}
			n++
			if !headings[sub.CommandPath()] {
				t.Errorf("docs/cli.md has no section \"### %s\"", sub.CommandPath())
			}
			walk(sub)
		}
	}
	walk(root)
	if n < 30 {
		t.Errorf("only %d commands found in the tree", n)
	}
}

// textExtensions are the files of the documentation, the examples and the
// scripts that are read as text.
var textExtensions = map[string]bool{
	".md": true, ".ts": true, ".json": true, ".yaml": true, ".yml": true, ".sh": true,
	".service": true, ".svg": true, ".css": true, ".txt": true,
}

// The pages, the examples and the scripts hold none of the characters the
// commands escape (control characters other than line breaks and tabs,
// bidirectional and invisible format characters, bytes that are not
// UTF-8): such a character is invisible or reorders text where it is read.
func TestNoHiddenCharactersInTheDocs(t *testing.T) {
	root := filepath.Join("..", "..")
	files := []string{filepath.Join(root, "README.md"), filepath.Join(root, "AGENTS.md")}
	for _, dir := range []string{"docs", "examples", "scripts"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := d.Name()
			if d.IsDir() {
				if name == "node_modules" || name == "dist" || (strings.HasPrefix(name, ".") && path != filepath.Join(root, dir)) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasPrefix(name, ".") && textExtensions[filepath.Ext(name)] {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) < 30 {
		t.Fatalf("only %d files found", len(files))
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for n, line := range strings.Split(string(data), "\n") {
			if got := escape(line, true); got != line {
				t.Errorf("%s:%d holds a hidden character: %s", path, n+1, got)
			}
		}
	}
}

// fence matches a line that may open or close a code block: three
// backticks, then nothing or a language word.
var fence = regexp.MustCompile("^```[A-Za-z0-9_+-]*$")

// Every line of a page that starts with three backticks is a fence: an
// opening one (with an optional language word) or a closing one. A
// closing fence followed by text does not close the block, and the rest
// of the page renders as code.
func TestCodeFencesInTheDocs(t *testing.T) {
	pages, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("%d pages: %v", len(pages), err)
	}
	for _, page := range pages {
		data, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "```") && !fence.MatchString(line) {
				t.Errorf("%s:%d: a fence with text after it: %q", page, i+1, line)
			}
		}
	}
}
