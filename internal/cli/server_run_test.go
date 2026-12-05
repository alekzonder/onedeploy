package cli

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// masterConfig writes a configuration of the master in a temporary
// directory, listening on a free loopback port without TLS; extra is
// added at the end. It returns the path of the file and of the database.
func masterConfig(t *testing.T, extra string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := `listen: 127.0.0.1:0
tls: off
paths:
  data: data
products:
  crafter:
    environments:
      testing: { deploy: auto }
      production: { deploy: approve, after: testing }
` + extra
	path := filepath.Join(dir, "server.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, filepath.Join(dir, "data", "onedeploy.db")
}

// master is a running "onedeploy server".
type master struct {
	addr   string
	cancel context.CancelFunc
	done   chan int
	mu     sync.Mutex
	stderr strings.Builder // every line the command logged
}

// listeningRE finds the address in the listening line, text or json.
var listeningRE = regexp.MustCompile(`msg=listening address=(\S+)|"msg":"listening","address":"([^"]+)"`)

// startMaster runs "onedeploy server -c path" and waits for the line that
// says where it listens; the address is read from its stderr.
func startMaster(t *testing.T, path string) *master {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := &master{cancel: cancel, done: make(chan int, 1)}
	pr, pw := io.Pipe()
	addr := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			m.mu.Lock()
			m.stderr.WriteString(sc.Text() + "\n")
			m.mu.Unlock()
			if g := listeningRE.FindStringSubmatch(sc.Text()); g != nil {
				addr <- g[1] + g[2]
			}
		}
	}()
	go func() {
		var out bytes.Buffer
		code := executeContext(ctx, []string{"server", "-c", path}, strings.NewReader(""), &out, pw)
		_ = pw.Close()
		m.done <- code
	}()
	t.Cleanup(func() {
		cancel()
		<-m.done
	})
	select {
	case m.addr = <-addr:
	case code := <-m.done:
		m.done <- code
		t.Fatalf("the master exited %d:\n%s", code, m.log())
	case <-time.After(20 * time.Second):
		t.Fatalf("the master does not listen:\n%s", m.log())
	}
	return m
}

func (m *master) log() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stderr.String()
}

// stop cancels the command's context and returns its exit code.
func (m *master) stop(t *testing.T) int {
	t.Helper()
	m.cancel()
	select {
	case code := <-m.done:
		m.done <- code
		return code
	case <-time.After(60 * time.Second):
		t.Fatal("the master did not stop")
		return -1
	}
}

func TestServerCommandStartsAndStops(t *testing.T) {
	path, db := masterConfig(t, "")
	m := startMaster(t, path)
	resp, err := http.Get("http://" + m.addr + "/api/v1/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"openapi": "3.1.0"`)) {
		t.Errorf("openapi: %d %.100s", resp.StatusCode, body)
	}
	if code := m.stop(t); code != 0 {
		t.Errorf("exit %d:\n%s", code, m.log())
	}
	log := m.log()
	first, _, _ := strings.Cut(log, "\n")
	for _, want := range []string{"msg=\"the master starts\"", "version=", "config=" + path, "database=" + db,
		"listen=127.0.0.1:0", "tls=false", "products=1", "environments=2"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first line lacks %q: %s", want, first)
		}
	}
	if !strings.Contains(log, `msg="the master stopped" running_deployments=0`) {
		t.Errorf("no stop line:\n%s", log)
	}
	if _, err := os.Stat(db + ".lock"); err != nil {
		t.Errorf("lock file: %v", err)
	}
}

func TestServerCommandRefusesASecondMaster(t *testing.T) {
	path, db := masterConfig(t, "")
	m := startMaster(t, path)
	code, out, errs := runCommand(t, "server", "-c", path)
	if code != 1 || out != "" || errs != "onedeploy: another onedeploy server is using "+db+"\n" {
		t.Errorf("second master: %d %q %q", code, out, errs)
	}
	if code := m.stop(t); code != 0 {
		t.Errorf("first master: %d", code)
	}
	// Once the first stopped, the database is free; token commands never
	// took the lock.
	if code, _, errs := runCommand(t, "server", "token", "list", "-c", path); code != 0 {
		t.Errorf("token list: %d %s", code, errs)
	}
	m2 := startMaster(t, path)
	if code, _, errs := runCommand(t, "server", "token", "create", "--kind", "user", "--name", "bob", "-c", path); code != 0 {
		t.Errorf("token create while a master runs: %d %s", code, errs)
	}
	if code := m2.stop(t); code != 0 {
		t.Errorf("second run: %d", code)
	}
}

// runCommand runs onedeploy with a context that is never cancelled.
func runCommand(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := executeContext(context.Background(), args, strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestServerCommandLogFile(t *testing.T) {
	logDir := filepath.Join(t.TempDir(), "logs", "master")
	path, _ := masterConfig(t, "log:\n  dir: "+logDir+"\n  format: json\n")
	m := startMaster(t, path)
	if code := m.stop(t); code != 0 {
		t.Fatalf("exit %d", code)
	}
	file := filepath.Join(logDir, "onedeploy-server.log")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"msg":"the master starts"`, `"msg":"listening"`, `"msg":"the master stopped"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("the log file lacks %s:\n%s", want, data)
		}
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("log file mode: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(logDir); err != nil || fi.Mode().Perm() != 0o750 {
		t.Errorf("log dir mode: %v %v", fi.Mode(), err)
	}
	if !strings.Contains(m.log(), `"msg":"the master starts"`) {
		t.Errorf("stderr lacks the lines:\n%s", m.log())
	}
}

func TestServerCommandConfigError(t *testing.T) {
	path, _ := masterConfig(t, "bogus: 1\n")
	code, out, errs := runCommand(t, "server", "-c", path)
	if code != 2 || out != "" || !strings.Contains(errs, path) || !strings.Contains(errs, "line 10") || !strings.Contains(errs, "bogus") {
		t.Errorf("%d %q %q", code, out, errs)
	}
	code, _, errs = runCommand(t, "server", "-c", filepath.Join(t.TempDir(), "missing.yaml"))
	if code != 2 || !strings.Contains(errs, "missing.yaml") {
		t.Errorf("missing file: %d %q", code, errs)
	}
	code, _, _ = runCommand(t, "server", "extra")
	if code != 2 {
		t.Errorf("an argument: %d", code)
	}
}

func TestServerCommandRefusesAMissingPasswordFile(t *testing.T) {
	path, dbPath := masterConfig(t, "    registry: {description: registry.example.org/crafter/deploy-config, username: pull, password_file: missing.password}\n")
	code, out, errs := runCommand(t, "server", "-c", path)
	if code != 2 || out != "" || !strings.Contains(errs, path+": product crafter: registry.password_file: ") ||
		!strings.Contains(errs, "missing.password") {
		t.Errorf("%d %q %q", code, out, errs)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Errorf("the database was made: %v", err)
	}
}

func TestServerCommandRefusesADatabaseOf010(t *testing.T) {
	path, dbPath := masterConfig(t, "")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL); INSERT INTO schema_version(version) VALUES (3)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	code, _, errs := runCommand(t, "server", "-c", path)
	if code != 1 || !strings.Contains(errs, "made by onedeploy 0.1.0") {
		t.Errorf("server: %d %q", code, errs)
	}
	code, _, errs = runCommand(t, "server", "token", "list", "-c", path)
	if code != 1 || !strings.Contains(errs, "made by onedeploy 0.1.0") {
		t.Errorf("token list: %d %q", code, errs)
	}
}

func TestServerCommandCannotListen(t *testing.T) {
	path, _ := masterConfig(t, "")
	ln := startMaster(t, path) // holds a port
	other, _ := masterConfig(t, "")
	data, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(data), "listen: 127.0.0.1:0", "listen: "+ln.addr, 1)
	if err := os.WriteFile(other, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runCommand(t, "server", "-c", other)
	if code != 1 || !strings.Contains(errs, "listen on "+ln.addr) {
		t.Errorf("%d %q", code, errs)
	}
	tlsCfg := strings.Replace(string(data), "tls: off", "tls: { cert: missing.crt, key: missing.key }", 1)
	if err := os.WriteFile(other, []byte(tlsCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs = runCommand(t, "server", "-c", other)
	if code != 1 || !strings.Contains(errs, "missing.crt") {
		t.Errorf("tls: %d %q", code, errs)
	}
}
