package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/alekzonder/onedeploy/internal/client"
	"github.com/alekzonder/onedeploy/internal/configfile"
	"github.com/alekzonder/onedeploy/internal/names"
)

// The environment variables of the client commands.
const (
	envServer = "ONEDEPLOY_SERVER"
	envToken  = "ONEDEPLOY_TOKEN"
	envCAFile = "ONEDEPLOY_CA_FILE"
)

// clientFlags are the flags of the root that the client commands read.
type clientFlags struct {
	server, token, caFile string
}

// addClientFlags puts the client flags on the root. The token has no
// default, so that --help never shows one.
func (a *app) addClientFlags(root *cobra.Command) {
	f := root.PersistentFlags()
	f.StringVar(&a.flags.server, "server", "", "URL of the master, such as https://deploy.example.org:8443 (client commands; else $"+envServer+", else the client file)")
	f.StringVar(&a.flags.token, "token", "", "user token for the master (client commands; else $"+envToken+", else the client file, which are safer: a command line is visible to other users of the host)")
	f.StringVar(&a.flags.caFile, "ca-file", "", "PEM file of a CA to trust for the master's certificate (client commands; else $"+envCAFile+", else the client file)")
}

// clientFileHelp is the part of the help of every client command that
// says where the master and the token come from.
const clientFileHelp = `The master (server), the token and the CA file are each taken from the first
place that has them: the flags --server, --token and --ca-file; else the
environment ONEDEPLOY_SERVER, ONEDEPLOY_TOKEN and ONEDEPLOY_CA_FILE; else the
client file ~/.config/onedeploy/client.yaml ($XDG_CONFIG_HOME/onedeploy/
client.yaml when XDG_CONFIG_HOME is set), with the keys server, token or
token_file, and ca_file; relative paths in it are taken from its directory.
The client file is read when any of the three is still missing; a file that
does not exist is fine. A file that cannot be read or parsed is an error
when the server or the token must come from it; when only the CA file is
missing, it is a warning and its ca_file is not used. token_file is read
only when the token comes from the file. Prefer the environment or the file
for the token: a command line is visible to other users of the host. A
warning is printed when the token goes over plain http to a host other than
this one, and when the file the token is taken from can be read by others
than its owner.`

// clientFilePath is the client file: $XDG_CONFIG_HOME/onedeploy/client.yaml,
// else ~/.config/onedeploy/client.yaml.
func clientFilePath() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "onedeploy", "client.yaml")
	}
	return filepath.Join(configfile.Home(), ".config", "onedeploy", "client.yaml")
}

// clientFile is the content of client.yaml.
type clientFile struct {
	Server    string `yaml:"server"`
	Token     string `yaml:"token"`
	TokenFile string `yaml:"token_file"`
	CAFile    string `yaml:"ca_file"`

	TokenFrom string `yaml:"-"` // the file the token was read from; "" for none
}

// readClientFile reads the client file; a missing file is empty. Relative
// paths are resolved against its directory. With needToken, the token of
// token_file is read into Token and TokenFrom names the file the token was
// read from; without, token_file is not opened. Every error starts with
// the path of the client file.
func readClientFile(path string, needToken bool) (*clientFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &clientFile{}, nil
	}
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var f clientFile
	if err := configfile.Decode(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Token != "" && f.TokenFile != "" {
		return nil, fmt.Errorf("%s: give token or token_file, not both", path)
	}
	dir := filepath.Dir(path)
	f.CAFile = configfile.Abs(dir, f.CAFile)
	if f.Token != "" {
		f.TokenFrom = path
	}
	if f.TokenFile != "" && needToken {
		f.TokenFrom = configfile.Abs(dir, f.TokenFile)
		if f.Token, err = readTokenFile(f.TokenFrom); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return &f, nil
}

// fromClientFile fills what is still missing of server, token and CA file
// from the client file. A file that cannot be used is an error when the
// server or the token must come from it, else a warning: its ca_file is
// not used. token_file is read only when the token comes from the file;
// the file the token is taken from is checked for its permissions.
func (a *app) fromClientFile(path, server, token, ca string) (string, string, string, error) {
	f, err := readClientFile(path, token == "")
	if err != nil {
		if server == "" || token == "" {
			return "", "", "", &exitError{code: exitUsage, msg: err.Error()}
		}
		a.warn(fmt.Sprintf("warning: %v; ca_file is not read from it", err))
		return server, token, ca, nil
	}
	if token == "" && f.Token != "" {
		token = f.Token
		warnReadable(f.TokenFrom, a.warn)
	}
	if server == "" {
		server = f.Server
	}
	if ca == "" {
		ca = f.CAFile
	}
	return server, token, ca, nil
}

// warnReadable warns when a file that holds the token can be read by its
// group or by anybody.
func warnReadable(path string, warn func(string)) {
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		warn(fmt.Sprintf("warning: %s holds the token and can be read by others than its owner: chmod 600 %s", path, path))
	}
}

// plainHTTPWarning is the warning about a token sent without TLS to a host
// that is not this one; "" for https and for loopback.
func plainHTTPWarning(server string) string {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "http" {
		return ""
	}
	host := u.Hostname()
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); name == "localhost" || (ip != nil && ip.IsLoopback()) {
		return ""
	}
	return "warning: the token is sent without TLS to " + host
}

// readTokenFile reads a token: a regular file holding one non-empty line.
// Errors never carry the content.
func readTokenFile(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("token_file %s: not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	tok := strings.TrimSpace(string(data))
	switch {
	case tok == "":
		return "", fmt.Errorf("token_file %s is empty", path)
	case strings.ContainsAny(tok, "\r\n"):
		return "", fmt.Errorf("token_file %s must hold the token on one line", path)
	}
	return tok, nil
}

// session is a client of the master for one command.
type session struct {
	ctx    context.Context
	c      *client.Client
	server string
	file   string // the client file, for messages
}

// session builds the client: each of server, token and CA file comes from
// the flag, else the environment, else the client file. No server or no
// token is a configuration error.
func (a *app) session(ctx context.Context) (*session, error) {
	server, token, ca := a.flags.server, a.flags.token, a.flags.caFile
	fill := func(dst *string, v string) {
		if *dst == "" {
			*dst = v
		}
	}
	fill(&server, os.Getenv(envServer))
	fill(&token, os.Getenv(envToken))
	fill(&ca, os.Getenv(envCAFile))
	path := clientFilePath()
	if server == "" || token == "" || ca == "" {
		var err error
		if server, token, ca, err = a.fromClientFile(path, server, token, ca); err != nil {
			return nil, err
		}
	}
	switch {
	case server == "":
		return nil, usageErrorf("no master is configured: give --server and --token, set %s and %s, or write server and token (or token_file) in %s",
			envServer, envToken, path)
	case token == "":
		return nil, usageErrorf("no token for the master %s: give --token, set %s, or write token (or token_file) in %s", server, envToken, path)
	}
	c, err := client.New(server, token, ca)
	if err != nil {
		return nil, &exitError{code: exitUsage, msg: err.Error()}
	}
	if w := plainHTTPWarning(server); w != "" {
		a.warn(w)
	}
	return &session{ctx: ctx, c: c, server: server, file: path}, nil
}

// warn writes one warning line on stderr.
func (a *app) warn(msg string) {
	fmt.Fprintf(a.stderr, "onedeploy: %s\n", safe(msg))
}

// do calls the master; out may be a *[]byte for the answer as it is. Any
// error is ready to be returned by the command.
func (s *session) do(method, path string, in, out any) error {
	return s.fail(s.c.Do(s.ctx, method, path, in, out))
}

// fail turns an error of the client into the error of the command: the
// master's message (with a hint about the token for 401 and 403), or a
// master that cannot be reached.
func (s *session) fail(err error) error {
	if err == nil {
		return nil
	}
	var ce *client.Error
	if errors.As(err, &ce) {
		msg := safe(ce.Message)
		if ce.Status == http.StatusUnauthorized || ce.Status == http.StatusForbidden {
			msg += fmt.Sprintf("\n  hint: the token is taken from --token, else %s, else token or token_file in %s; a user token is needed", envToken, s.file)
		}
		return &exitError{code: exitFailed, msg: msg}
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if errors.Is(err, context.Canceled) {
			return &exitError{code: exitFailed, msg: "interrupted"}
		}
		return &exitError{code: exitFailed, msg: safe(fmt.Sprintf("cannot reach the master at %s: %v", s.server, ue.Err))}
	}
	return &exitError{code: exitFailed, msg: safe(err.Error())}
}

// The values of --output.
const (
	outputText = "text"
	outputJSON = "json"
)

// addOutputFlag adds --output to a listing or show command.
func addOutputFlag(cmd *cobra.Command, v *string) {
	cmd.Flags().StringVarP(v, "output", "o", outputText, "output format: text or json (the API's JSON, indented)")
}

func checkOutput(v string) error {
	if v != outputText && v != outputJSON {
		return usageErrorf("--output %q: want text or json", v)
	}
	return nil
}

// printRawJSON prints an answer of the API, indented.
func (a *app) printRawJSON(raw []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, bytes.TrimSpace(raw), "", "  "); err != nil {
		return &exitError{code: exitFailed, msg: fmt.Sprintf("the answer of the master is not JSON: %v", err)}
	}
	buf.WriteByte('\n')
	_, err := a.stdout.Write(buf.Bytes())
	return err
}

// decodeAnswer decodes an answer of the API.
func decodeAnswer(raw []byte, v any) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return &exitError{code: exitFailed, msg: fmt.Sprintf("decode the answer of the master: %v", err)}
	}
	return nil
}

// table writes aligned columns, two spaces apart. Every cell and every
// argument of a line goes through safe: a table never prints a control
// character it was given.
type table struct{ tw *tabwriter.Writer }

func newTable(w io.Writer) *table { return &table{tw: tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)} }

// row writes one row; each cell is printed with fmt.Sprint, then escaped.
func (t *table) row(cells ...any) {
	parts := make([]string, len(cells))
	for i, c := range cells {
		parts[i] = safe(fmt.Sprint(c))
	}
	fmt.Fprintln(t.tw, strings.Join(parts, "\t"))
}

// line writes a line outside the columns (it ends a block of aligned
// rows); the arguments are escaped as by outf.
func (t *table) line(format string, args ...any) { outf(t.tw, format+"\n", args...) }

func (t *table) flush() error { return t.tw.Flush() }

// safe returns s with every control character (C0, DEL, C1, also line
// breaks and tabs) and every byte that is not UTF-8 shown as a visible
// escape such as \x1b, \r, \n or \u0085; so are the bidirectional and
// invisible format characters (\u202e, \u200b, ...). Every string that
// comes from the master or a module goes through it (or safeText) before
// it reaches the terminal; JSON output is left as the master sent it.
func safe(s string) string { return escape(s, false) }

// safeText is safe for a text of several lines: it keeps line breaks and
// tabs.
func safeText(s string) string { return escape(s, true) }

func escape(s string, text bool) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case text && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && r < 0xa0, hidden(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// hidden reports the bidirectional and invisible format characters that
// can reorder or hide text on a terminal.
func hidden(r rune) bool {
	switch {
	case r == 0x061c, r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e,
		r == 0x2028, r == 0x2029, r >= 0x2060 && r <= 0x2069, r == 0xfeff:
		return true
	}
	return false
}

// outf is fmt.Fprintf for text that may hold what the master sent: every
// argument that is not a number or a bool (strings, errors, Stringers,
// slices, maps, structs, ...) is printed with fmt.Sprint and escaped by
// safe; numbers and bools stay as they are for their verbs (%d, %5.1f,
// %t, a * width). The format is the program's own.
func outf(w io.Writer, format string, args ...any) {
	for i, a := range args {
		if a == nil {
			continue
		}
		switch reflect.ValueOf(a).Kind() {
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
			if _, ok := a.(fmt.Stringer); !ok {
				continue
			}
		}
		args[i] = safe(fmt.Sprint(a))
	}
	fmt.Fprintf(w, format, args...)
}

// checkLimit checks --limit: from 1 to 1000, as the master takes it.
func checkLimit(n int) error {
	if n < 1 || n > 1000 {
		return usageErrorf("--limit %d: must be from 1 to 1000", n)
	}
	return nil
}

// timeText is a time in UTC as 2006-01-02 15:04:05; "-" for none.
func timeText(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04:05")
}

// orDash is v, or "-" when it is empty.
func orDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

// shortRevision is the first 7 characters of a commit.
func shortRevision(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

// checkNames checks the names of a product and, when given, an environment.
func checkNames(product string, environment ...string) error {
	if err := names.Check("product", product); err != nil {
		return usageErrorf("%v", err)
	}
	for _, e := range environment {
		if err := names.Check("environment", e); err != nil {
			return usageErrorf("%v", err)
		}
	}
	return nil
}

// pairPath is the API path of an environment.
func pairPath(product, environment string) string {
	return "/api/v1/products/" + product + "/environments/" + environment
}
