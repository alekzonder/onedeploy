// Package store is the SQLite database of the master: the schema and its
// migrations, and the queries on top of it.
package store

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"modernc.org/sqlite" // pure Go driver, registered as "sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed schema.sql
var schema1 string

//go:embed schema2.sql
var schema2 string

//go:embed schema3.sql
var schema3 string

//go:embed schema4.sql
var schema4 string

//go:embed schema5.sql
var schema5 string

//go:embed schema6.sql
var schema6 string

//go:embed schema7.sql
var schema7 string

// migrations[i] brings the database to version i+1.
var migrations = []string{schema1, schema2, schema3, schema4, schema5, schema6, schema7}

// ErrOldDatabase is returned by Open for a database written by onedeploy
// 0.1.0 (schema versions 1 to 3): nothing is migrated.
var ErrOldDatabase = errors.New("the database was made by onedeploy 0.1.0")

// oldSchemaVersions is the highest schema version 0.1.0 and its development wrote.
const oldSchemaVersions = 3

// Store is an open database.
type Store struct {
	db  *sql.DB
	now func() time.Time // the clock; tests replace it
}

// Open opens the database at path and creates it, with mode 0600 and its
// directory with mode 0700, when missing. It applies the migrations the file
// lacks; a file written by a newer program is an error.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create the directory of the database: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create the database %s: %w", path, err)
	}
	_ = f.Close()

	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)") // first: switching to WAL below may have to wait for another process
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	// Every transaction takes the write lock when it begins, so that a
	// number or a version read inside it cannot go stale before it writes.
	q.Add("_txlock", "immediate")
	u := url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("open the database %s: %w", path, err)
	}
	// One connection: this program has a single writer at a time and the
	// pragmas above are per connection; a single connection rules out
	// SQLITE_BUSY between pooled connections.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: func() time.Time { return time.Now().UTC() }}
	if err := s.migrateRetrying(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrateWait bounds, in wall-clock time, how long migrateRetrying waits
// for another process.
const migrateWait = 10 * time.Second

// migrateRetrying runs migrate again while another process holds the file:
// SQLite reports a lock conflict met while switching a new file to WAL at
// once, without waiting for busy_timeout.
func (s *Store) migrateRetrying() error {
	deadline := time.Now().Add(migrateWait)
	for {
		err := s.migrate()
		if err == nil || !isBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// isBusy reports whether the driver said SQLITE_BUSY (any extended code).
func isBusy(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code()&0xff == sqlite3.SQLITE_BUSY
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	// The version is read inside a transaction that already holds the write
	// lock: of two processes opening a new file, the second sees the version
	// the first wrote.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var cur int
	err = tx.QueryRow(`SELECT version FROM schema_version`).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		cur = 0
	} else if err != nil {
		return err
	}
	if cur >= 1 && cur <= oldSchemaVersions {
		return fmt.Errorf("%w (schema version %d): this version cannot use it and migrates nothing. Stop the master, move the file away and start again: the new database starts empty (tokens, releases, history)", ErrOldDatabase, cur)
	}
	if cur > len(migrations) {
		return fmt.Errorf("the schema version is %d, this program knows up to %d: use a newer onedeploy", cur, len(migrations))
	}
	for v := cur + 1; v <= len(migrations); v++ {
		if _, err := tx.Exec(migrations[v-1]); err != nil {
			return fmt.Errorf("migration %d: %w", v, err)
		}
		if cur == 0 && v == 1 {
			_, err = tx.Exec(`INSERT INTO schema_version(version) VALUES (?)`, v)
		} else {
			_, err = tx.Exec(`UPDATE schema_version SET version = ?`, v)
		}
		if err != nil {
			return fmt.Errorf("migration %d: %w", v, err)
		}
	}
	return tx.Commit()
}
