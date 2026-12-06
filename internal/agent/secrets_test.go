package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/internal/secrets"
	"github.com/alekzonder/onedeploy/internal/state"
)

// fakeReader is a secrets provider in memory: values by path and version.
// It counts the reads.
type fakeReader struct {
	mu     sync.Mutex
	values map[string]map[int]string
	fail   map[string]error // by path
	reads  []string         // "path@version"
}

func (f *fakeReader) Read(_ context.Context, path string, version int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, fmt.Sprintf("%s@%d", path, version))
	if err := f.fail[path]; err != nil {
		return nil, err
	}
	v, ok := f.values[path][version]
	if !ok {
		return nil, secrets.ErrNotFound
	}
	return []byte(v), nil
}

func (f *fakeReader) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

const dbPath = "onedeploy/crafter/testing/web/db_password"

func withReader(r secrets.Reader) func(*Agent) {
	return func(a *Agent) { a.WithSecrets(r) }
}

// secretTask is a task of the kind for web at the version with the secrets
// (name -> version) and the references the master sends for them.
func secretTask(kind, version string, sec state.Secrets) api.Task {
	t := releaseTask(version, nil)
	t.Kind = kind
	t.Spec.Secrets = sec
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range sec {
			if !yield(k) {
				return
			}
		}
	}) {
		t.Secrets = append(t.Secrets, api.SecretRef{Name: name, Path: "onedeploy/crafter/testing/web/" + name, Version: sec[name]})
	}
	return t
}

func (ta *testAgent) secretsDir() string { return ta.serviceDir() + ".secrets" }

// versionFiles lists <secrets dir>/<name>/<version> as "name/version".
func (ta *testAgent) versionFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	names, err := os.ReadDir(ta.secretsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		vs, err := os.ReadDir(filepath.Join(ta.secretsDir(), n.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vs {
			out = append(out, n.Name()+"/"+v.Name())
		}
	}
	return out
}

// mustRun runs a task of web with the secrets and fails the test unless it
// succeeded.
func mustRun(t *testing.T, m *master, kind, version string, sec state.Secrets) {
	t.Helper()
	if res := m.run(secretTask(kind, version, sec), nil); !res.OK {
		t.Fatalf("%s %s: %+v", kind, version, res)
	}
}

func (ta *testAgent) wantFiles(t *testing.T, what string, want ...string) {
	t.Helper()
	if got := ta.versionFiles(t); !slices.Equal(got, want) {
		t.Errorf("files %s: %v, want %v", what, got, want)
	}
}

// wantSecretFile checks the mode and the content of a version file and the
// modes of its directories.
func (ta *testAgent) wantSecretFile(t *testing.T, name, version, content string) {
	t.Helper()
	file := filepath.Join(ta.secretsDir(), name, version)
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("the file %s: %v %v", file, fi, err)
	}
	for _, d := range []string{ta.secretsDir(), filepath.Dir(file)} {
		if di, err := os.Stat(d); err != nil || di.Mode().Perm() != 0o700 {
			t.Errorf("directory %s: %v %v", d, di, err)
		}
	}
	if data, _ := os.ReadFile(file); string(data) != content {
		t.Errorf("content of %s: %q", file, data)
	}
}

func TestAgentWritesSecretFiles(t *testing.T) {
	m := newMaster(t)
	r := &fakeReader{values: map[string]map[int]string{dbPath: {1: "one", 2: "two", 3: "three $ecret\n"}}}
	ta := startAgent(t, m, testConfig(t, t.TempDir()), withReader(r))
	m.online()

	mustRun(t, m, "prepare", "1", state.Secrets{"db_password": 1})
	ta.wantSecretFile(t, "db_password", "1", "one")
	mustRun(t, m, "release", "1", state.Secrets{"db_password": 1})
	if n := r.readCount(); n != 1 {
		t.Errorf("an existing file was read again: %d reads", n)
	}
	mustRun(t, m, "release", "2", state.Secrets{"db_password": 2})
	mustRun(t, m, "release", "3", state.Secrets{"db_password": 3})
	// The last two completed releases keep their versions; 1 is stale.
	ta.wantFiles(t, "after three releases", "db_password/2", "db_password/3")
	ta.wantSecretFile(t, "db_password", "3", "three $ecret\n")
	f := ta.serviceFile(t)
	if f.Released == nil || f.Released.Secrets["db_password"] != 3 || f.PreviousSecrets["db_password"] != 2 {
		t.Errorf("record %+v", f)
	}

	// A failed release removes nothing; neither does the release of what runs.
	bad := secretTask("release", "4", state.Secrets{"db_password": 1})
	bad.Spec.Params = map[string]any{"fail": "release"}
	if res := m.run(bad, nil); res.OK {
		t.Fatalf("failed release: %+v", res)
	}
	ta.wantFiles(t, "after a failed release", "db_password/1", "db_password/2", "db_password/3")
	mustRun(t, m, "release", "3", state.Secrets{"db_password": 3})
	ta.wantFiles(t, "after the same release", "db_password/2", "db_password/3")

	if res := m.run(removeTask(), nil); !res.OK {
		t.Fatalf("remove: %+v", res)
	}
	if _, err := os.Stat(ta.secretsDir()); !os.IsNotExist(err) {
		t.Errorf("the secrets directory is still there: %v", err)
	}
}

// TestTwoSlotsHaveTheirOwnSecrets: each slot of a service has its own
// secrets directory; removing one leaves the other's.
func TestTwoSlotsHaveTheirOwnSecrets(t *testing.T) {
	m := newMaster(t)
	r := &fakeReader{values: map[string]map[int]string{dbPath: {1: "one", 2: "two"}}}
	ta := startAgent(t, m, testConfig(t, t.TempDir()), withReader(r))
	m.online()
	slotSecretTask := func(kind, version string, secret int) api.Task {
		task := secretTask(kind, version, state.Secrets{"db_password": secret})
		task.Slot = version
		if kind == "remove" {
			task.Spec, task.Secrets = nil, nil
		}
		return task
	}
	for _, task := range []api.Task{slotSecretTask("release", "7", 1), slotSecretTask("release", "8", 2)} {
		if res := m.run(task, nil); !res.OK {
			t.Fatalf("release web@%s: %+v", task.Slot, res)
		}
	}
	base := filepath.Join(ta.cfg.Paths.State, "services", "crafter", "testing")
	files := func(unit string) []string {
		t.Helper()
		var out []string
		_ = filepath.WalkDir(filepath.Join(base, unit+".secrets"), func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				data, _ := os.ReadFile(path)
				rel, _ := filepath.Rel(base, path)
				out = append(out, rel+"="+string(data))
			}
			return nil
		})
		return out
	}
	want7, want8 := []string{"web@7.secrets/db_password/1=one"}, []string{"web@8.secrets/db_password/2=two"}
	if got := files("web@7"); !slices.Equal(got, want7) {
		t.Errorf("web@7: %q, want %q", got, want7)
	}
	if got := files("web@8"); !slices.Equal(got, want8) {
		t.Errorf("web@8: %q, want %q", got, want8)
	}
	if got := files("web"); got != nil {
		t.Errorf("the plain service has secrets: %q", got)
	}
	if res := m.run(slotSecretTask("remove", "7", 0), nil); !res.OK {
		t.Fatalf("remove web@7: %+v", res)
	}
	if got := files("web@7"); got != nil {
		t.Errorf("web@7 after its remove: %q", got)
	}
	if got := files("web@8"); !slices.Equal(got, want8) {
		t.Errorf("web@8 after the remove of web@7: %q, want %q", got, want8)
	}
}

// TestAgentStatusWithSecrets: status and check get the secrets directory
// and versions and read nothing from the provider; the released versions
// are converged, in a status task and in the periodic report.
func TestAgentStatusWithSecrets(t *testing.T) {
	m := newMaster(t)
	r := &fakeReader{values: map[string]map[int]string{dbPath: {3: "three"}}}
	startAgent(t, m, testConfig(t, t.TempDir()), withReader(r))
	m.online()
	mustRun(t, m, "release", "3", state.Secrets{"db_password": 3})

	reads := r.readCount()
	st := secretTask("status", "3", state.Secrets{"db_password": 3})
	st.Secrets = nil
	if res := m.run(st, nil); !res.OK || res.Status == nil || !res.Status.Converged {
		t.Errorf("status of the release: %+v", res)
	}
	st.Spec.Secrets = state.Secrets{"db_password": 5}
	if res := m.run(st, nil); !res.OK || res.Status == nil || res.Status.Converged {
		t.Errorf("status of another version: %+v", res)
	}
	chk := secretTask("check", "3", state.Secrets{"db_password": 9})
	chk.Secrets = nil
	if res := m.run(chk, nil); !res.OK {
		t.Errorf("check: %+v", res)
	}
	if r.readCount() != reads {
		t.Errorf("status or check read from the provider: %v", r.reads)
	}
	waitFor(t, "a converged report", func() bool {
		svcs, err := m.st.AgentServices("crafter", "testing")
		if err != nil || len(svcs["web1"]) != 1 {
			return false
		}
		s := svcs["web1"][0]
		return s.Released != nil && s.Released.Secrets["db_password"] == 3 && s.Status.Converged
	})
}

// leaked is a value that sits in the provider's answers to the failing
// reads: it must appear nowhere.
const leaked = "s3cr3t-leaked-value"

// newBaoReader is a real OpenBao over a fake whose data answers are, by
// path: a good entry (api_key), an entry with the value in a wrong field
// (db_password), an answer that is not JSON (tls_key); each holds leaked
// except the good one.
func newBaoReader(t *testing.T) *secrets.OpenBao {
	t.Helper()
	answers := map[string]string{
		"/v1/kv/data/onedeploy/crafter/testing/web/api_key": `{"data":{"data":{"value":"k"}}}`,
		"/v1/kv/data/" + dbPath:                             `{"data":{"data":{"password":"` + leaked + `"}}}`,
		"/v1/kv/data/onedeploy/crafter/testing/web/tls_key": `{"data":{"data":{"value":"` + leaked,
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	tokenFile := filepath.Join(t.TempDir(), "bao.token")
	if err := os.WriteFile(tokenFile, []byte("s.agent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := secrets.NewOpenBao(map[string]any{"addr": ts.URL, "token_file": tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestAgentSecretFailureNamesNoValue(t *testing.T) {
	m := newMaster(t)
	var logs bytes.Buffer
	ta := startAgent(t, m, testConfig(t, t.TempDir()), withReader(newBaoReader(t)), func(a *Agent) {
		a.log = slog.New(slog.NewTextHandler(&lockedWriter{w: &logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	m.online()
	var results []api.TaskResult
	res := m.run(secretTask("release", "1", state.Secrets{"api_key": 1, "db_password": 2}), nil)
	results = append(results, res)
	want := "secret db_password: " + dbPath + ` version 2: the entry has neither a "value" nor a "b64" field`
	if res.OK || res.Error != want {
		t.Errorf("result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(ta.serviceDir(), "calls")); !os.IsNotExist(err) {
		t.Errorf("the module was called: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ta.secretsDir(), "api_key", "1")); err != nil {
		t.Errorf("the secret read before the failure: %v", err)
	}
	res = m.run(secretTask("prepare", "1", state.Secrets{"tls_key": 1}), nil)
	results = append(results, res)
	if want := "secret tls_key: onedeploy/crafter/testing/web/tls_key version 1: the answer is not the JSON of a KV version 2 entry"; res.OK || res.Error != want {
		t.Errorf("result: %+v", res)
	}

	// A reference the agent does not trust.
	for _, c := range []struct {
		ref  api.SecretRef
		want string
	}{
		{api.SecretRef{Name: "../x", Path: "p", Version: 1}, `secret name "../x": must match`},
		{api.SecretRef{Name: "db_password", Path: dbPath, Version: 0}, "secret db_password: version 0 must be 1 or more"},
		{api.SecretRef{Name: "db_password", Path: dbPath, Version: 3}, "secret db_password: the master sent version 3 for version 2 of the spec"},
	} {
		task := secretTask("prepare", "1", state.Secrets{"db_password": 2})
		if c.ref.Name != "db_password" {
			task.Spec.Secrets = state.Secrets{c.ref.Name: 1}
		}
		if c.ref.Version == 0 {
			task.Spec.Secrets = state.Secrets{"db_password": 0}
		}
		task.Secrets = []api.SecretRef{c.ref}
		res := m.run(task, nil)
		if res.OK || !strings.HasPrefix(res.Error, c.want) {
			t.Errorf("%+v: %+v, want %q", c.ref, res, c.want)
		}
	}

	entries, _ := ReadJournal(ta.cfg.Paths.State, 0)
	ta.stop(t)
	if len(entries) == 0 || logs.Len() == 0 {
		t.Fatalf("nothing to look at: %d journal entries, %d bytes of log", len(entries), logs.Len())
	}
	for what, text := range map[string]string{"results": fmt.Sprintf("%+v", results), "journal": fmt.Sprintf("%+v", entries), "log": logs.String()} {
		if strings.Contains(text, leaked) {
			t.Errorf("the %s carries the value: %s", what, text)
		}
	}
}

// lockedWriter serialises the writes of the agent's goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestAgentWithoutProvider(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()))
	m.online()
	task := secretTask("release", "1", state.Secrets{"zz_key": 1, "db_password": 2})
	res := m.run(task, nil)
	if res.OK || res.Error != "secret db_password: this agent has no secrets provider" {
		t.Errorf("result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(ta.serviceDir(), "calls")); !os.IsNotExist(err) {
		t.Errorf("the module was called: %v", err)
	}

	// The files are there already: nothing needs the provider.
	for name, v := range map[string]string{"db_password": "2", "zz_key": "1"} {
		if err := os.MkdirAll(filepath.Join(ta.secretsDir(), name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ta.secretsDir(), name, v), []byte("x"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if res := m.run(task, nil); !res.OK {
		t.Errorf("release with the files there: %+v", res)
	}
}

func TestAgentRefusesSecretsWithoutReference(t *testing.T) {
	m := newMaster(t)
	ta := startAgent(t, m, testConfig(t, t.TempDir()), withReader(&fakeReader{}))
	m.online()
	task := releaseTask("1", nil)
	task.Spec.Secrets = state.Secrets{"zz_key": 1, "db_password": 2}
	res := m.run(task, nil)
	if res.OK || res.Error != "secret db_password: the master sent no reference for it" {
		t.Errorf("result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(ta.serviceDir(), "calls")); !os.IsNotExist(err) {
		t.Errorf("the module was called: %v", err)
	}
}

// TestSecretFilesAreWrittenDurably: a version file is never rewritten, so
// it is synced before the rename and its directory after it.
func TestSecretFilesAreWrittenDurably(t *testing.T) {
	if reflect.ValueOf(writeSecretFile).Pointer() != reflect.ValueOf(fsutil.WriteFileDurable).Pointer() {
		t.Error("secret files are not written with fsutil.WriteFileDurable")
	}
}
