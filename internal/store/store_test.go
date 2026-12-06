package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "onedeploy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func version(t *testing.T, s *Store) int {
	t.Helper()
	var v int
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestOpenCreatesSchema(t *testing.T) {
	s, path := openTemp(t)
	v := version(t, s)
	if v != 5 {
		t.Fatalf("version %d", v)
	}
	for _, table := range []string{"build_outcomes", "build_reports", "tokens", "releases", "environments", "revisions", "plans",
		"deployments", "steps", "tasks", "logs", "agents", "agent_services", "audit"} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
	var fk int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys=%d err=%v", fk, err)
	}
	var mode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode=%q err=%v", mode, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("file: %v %v", st, err)
	}
	dst, err := os.Stat(filepath.Dir(path))
	if err != nil || dst.Mode().Perm() != 0o700 {
		t.Errorf("dir: %v %v", dst, err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer func() { _ = s2.Close() }()
	if got := version(t, s2); got != v {
		t.Errorf("version %d after second open, was %d", got, v)
	}
	var rows int
	if err := s2.db.QueryRow(`SELECT COUNT(*) FROM schema_version`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("schema_version rows=%d err=%v", rows, err)
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	s, path := openTemp(t)
	if _, err := s.db.Exec(`UPDATE schema_version SET version = 999`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("expected an error for a newer schema")
	}
}

func TestRunningDeploymentIsUniquePerPair(t *testing.T) {
	s, _ := openTemp(t)
	ins := `INSERT INTO deployments(plan_id, product, environment, status, stage, revision, started, by_name, error)
		VALUES (0, 'p', 'e', ?, 0, 1, '2026-01-01T00:00:00Z', 'x', '')`
	if _, err := s.db.Exec(ins, "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ins, "succeeded"); err != nil {
		t.Fatalf("finished deployment: %v", err)
	}
	if _, err := s.db.Exec(ins, "running"); err == nil {
		t.Fatal("two running deployments for one pair")
	}
}

func TestOpenRacingOnANewFile(t *testing.T) {
	for i := 0; i < 30; i++ {
		path := filepath.Join(t.TempDir(), "onedeploy.db")
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for j := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := Open(path)
				if err == nil {
					err = s.Close()
				}
				errs[j] = err
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: %v", i, err)
			}
		}
	}
}

// busyError makes the driver report SQLITE_BUSY: one connection holds the
// write lock, another asks for it without waiting.
func busyError(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.db")
	open := func() *sql.DB {
		db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(0)&_txlock=immediate")
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	a, b := open(), open()
	if _, err := a.Exec(`CREATE TABLE x (y INTEGER)`); err != nil {
		t.Fatal(err)
	}
	tx, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = b.Begin()
	if err == nil {
		t.Fatal("the second writer got the lock")
	}
	return err
}

func TestIsBusy(t *testing.T) {
	if isBusy(errors.New("database is locked (5) (SQLITE_BUSY)")) {
		t.Error("text alone must not count as busy")
	}
	err := busyError(t)
	if !isBusy(fmt.Errorf("migration 1: %w", err)) {
		t.Errorf("a wrapped SQLITE_BUSY error is busy: %v", err)
	}
}

// databaseOf010 writes a database as 0.1.0 or its development did, at the
// schema version given: migrations 1 to version, executed as written.
func databaseOf010(t *testing.T, version int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	stmts := []string{`CREATE TABLE schema_version (version INTEGER NOT NULL)`}
	stmts = append(stmts, migrations[:version]...)
	stmts = append(stmts, fmt.Sprintf(`INSERT INTO schema_version(version) VALUES (%d)`, version))
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%.60s: %v", q, err)
		}
	}
	return path
}

func TestOpenRefusesADatabaseOf010(t *testing.T) {
	for _, v := range []int{1, 2, 3} {
		path := databaseOf010(t, v)
		_, err := Open(path)
		if !errors.Is(err, ErrOldDatabase) {
			t.Fatalf("version %d: err=%v", v, err)
		}
		for _, want := range []string{"database " + path + ":", "the database was made by onedeploy 0.1.0 (schema version " + fmt.Sprint(v) + ")", "migrates nothing", "starts empty"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("version %d: the message lacks %q: %v", v, want, err)
			}
		}
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		var got int
		if err := db.QueryRow(`SELECT version FROM schema_version`).Scan(&got); err != nil || got != v {
			t.Errorf("version %d: the file says %d (%v)", v, got, err)
		}
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'build_outcomes'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("version %d: build_outcomes exists (%d, %v)", v, n, err)
		}
		_ = db.Close()
	}
}

func TestMigrationFrom4KeepsTheRows(t *testing.T) {
	path := databaseOf010(t, 4)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO agents(name, version, registered, last_seen) VALUES ('web1', '0.2.0', '2026-12-03T10:00:00Z', '2026-12-03T10:00:00Z')`,
		`INSERT INTO agent_services(agent, product, environment, service, module, updated) VALUES ('web1', 'crafter', 'testing', 'web', 'docker', '2026-12-03T10:00:00Z')`,
		`INSERT INTO plans(product, environment, source, status, created, by_name) VALUES ('crafter', 'testing', 'x', 'applying', '2026-12-03T10:00:00Z', 'alice')`,
		`INSERT INTO deployments(plan_id, product, environment, status, started, by_name) VALUES (1, 'crafter', 'testing', 'running', '2026-12-03T10:00:00Z', 'alice')`,
		`INSERT INTO steps(deployment_id, seq, agent, service, kind, status) VALUES (1, 1, 'web1', 'web', 'release', 'pending')`,
		`INSERT INTO logs(deployment_id, seq, time, agent, service, text) VALUES (1, 1, '2026-12-03T10:00:00Z', 'web1', 'web', 'hello')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%.60s: %v", q, err)
		}
	}
	_ = db.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	svcs, err := st.AgentServices("crafter", "testing")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.Deployment(1)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.Log(1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(svcs["web1"]) != 1 || svcs["web1"][0].Slot != "" || svcs["web1"][0].Service != "web" {
		t.Errorf("services: %+v", svcs)
	}
	if len(d.Steps) != 1 || d.Steps[0].Slot != "" || len(rows) != 1 || rows[0].Slot != "" {
		t.Errorf("steps %+v, log %+v", d.Steps, rows)
	}
	if v := version(t, st); v != 5 {
		t.Errorf("version %d", v)
	}
	// The new primary key is in force: a plain service and a slot of it live side by side.
	a, b := svc("crafter", "testing", "web", "docker"), svc("crafter", "testing", "web", "docker")
	b.Slot = "7"
	if err := st.ReplaceAgentServices("web1", []api.ServiceStatus{a, b}); err != nil {
		t.Fatal(err)
	}
	if svcs, _ := st.AgentServices("crafter", "testing"); len(svcs["web1"]) != 2 {
		t.Errorf("services after the second report: %+v", svcs)
	}
}
