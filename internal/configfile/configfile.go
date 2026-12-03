// Package configfile holds what the configuration files of the master and
// the agent share: strict decoding with errors that name the line of the
// file, durations, paths and the default places.
package configfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/alekzonder/onedeploy/internal/spec"
)

// Decode reads exactly one YAML document into out. Unknown keys are errors;
// every error names the line of the file and says what is wrong, without
// the yaml library's preamble or Go types.
func Decode(data []byte, out any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("the file is empty")
		}
		return readError(err)
	}
	return spec.NoMoreDocuments(dec, "the file")
}

var wrongKindRe = regexp.MustCompile("^(line \\d+: )cannot unmarshal !!\\w+( `[^`]*`)? into (.*)$")

// readError turns a decoding error into lines that name the line of the
// file and say what is wrong.
func readError(err error) error {
	err = spec.YAMLError(err)
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	lines := make([]string, len(te.Errors))
	for i, m := range te.Errors {
		if g := wrongKindRe.FindStringSubmatch(m); g != nil {
			m = g[1] + "wrong kind of value: " + expected(g[3]) + " is expected"
		}
		lines[i] = m
	}
	return errors.New(strings.Join(lines, "\n"))
}

// expected names what a Go type of a raw config reads: a slice is a list,
// a map, an anonymous struct or a struct of a package (pkg.rawThing) a
// mapping, the rest a scalar.
func expected(goType string) string {
	switch {
	case strings.HasPrefix(goType, "[]"):
		return "a list"
	case strings.HasPrefix(goType, "map["), strings.HasPrefix(goType, "struct"), strings.Contains(goType, "."):
		return "a mapping"
	}
	return "a scalar"
}

// IsRoot reports whether the program runs as root.
func IsRoot() bool { return os.Geteuid() == 0 }

// Home is the home directory, "." when there is none.
func Home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// DefaultPath is /etc/onedeploy/<name> for root, else
// $HOME/.config/onedeploy/<name>.
func DefaultPath(name string) string {
	if IsRoot() {
		return filepath.Join("/etc/onedeploy", name)
	}
	return filepath.Join(Home(), ".config", "onedeploy", name)
}

// Abs resolves a relative path against dir; an empty or absolute path is
// returned as it is.
func Abs(dir, p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// Duration reads the value of a key that is a Go duration: empty is def,
// anything else must be a positive duration.
func Duration(key, text string, def time.Duration) (time.Duration, error) {
	if text == "" {
		return def, nil
	}
	v, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("%s %q: must be a duration such as 30s or 15m", key, text)
	}
	if v <= 0 {
		return 0, fmt.Errorf("%s %q: must be positive", key, text)
	}
	return v, nil
}

// LogDefaults fills in and checks the level (debug, info, warn or error;
// default info) and the format (text or json; default text) of a log.
func LogDefaults(level, format *string) error {
	if *level == "" {
		*level = "info"
	}
	if !slices.Contains([]string{"debug", "info", "warn", "error"}, *level) {
		return fmt.Errorf("log.level %q: must be debug, info, warn or error", *level)
	}
	if *format == "" {
		*format = "text"
	}
	if !slices.Contains([]string{"text", "json"}, *format) {
		return fmt.Errorf("log.format %q: must be text or json", *format)
	}
	return nil
}
