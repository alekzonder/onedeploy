// Package configfile holds what the configuration files of the master and
// the agent share: strict decoding with errors that name the line of the
// file, durations, paths and the default places.
package configfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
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

// readError turns a decoding error into lines that name the line of the
// file and say what is wrong.
func readError(err error) error {
	lines, ok := spec.YAMLLines(err)
	if !ok {
		return err
	}
	return errors.New(strings.Join(lines, "\n"))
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

// TokenFileWarning is the warning about a token file that its group or
// anybody can read; "" when it cannot be read by others or is not there.
func TokenFileWarning(path string) string {
	return SecretFileWarning(path, "the token")
}

// SecretFileWarning is the warning about a file holding what (such as
// "the token") that its group or anybody can read; "" when it cannot be
// read by others, is not there or path is empty.
func SecretFileWarning(path, what string) string {
	if path == "" {
		return ""
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Sprintf("%s holds %s and can be read by others than its owner: chmod 600 %s", path, what, path)
	}
	return ""
}

// SecretsParams resolves the paths among the params of a secrets provider
// (token_file, ca_file) against dir, in place.
func SecretsParams(dir string, params map[string]any) {
	for _, k := range []string{"token_file", "ca_file"} {
		if s, ok := params[k].(string); ok {
			params[k] = Abs(dir, s)
		}
	}
}

// PlainHTTPHost is the host of an http:// URL that is not this machine
// (localhost or a loopback address): what a token sent to it travels to in
// clear. ok is false for https, for loopback and for a URL that does not
// parse.
func PlainHTTPHost(addr string) (host string, ok bool) {
	u, err := url.Parse(addr)
	if err != nil || u.Scheme != "http" {
		return "", false
	}
	host = u.Hostname()
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); name == "localhost" || (ip != nil && ip.IsLoopback()) {
		return "", false
	}
	return host, true
}
