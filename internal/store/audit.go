package store

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// Audit appends an entry to the audit log; a zero e.Time is the store's clock.
func (s *Store) Audit(e api.AuditEntry) error {
	t := e.Time
	if t.IsZero() {
		t = s.now()
	}
	ok := 0
	if e.OK {
		ok = 1
	}
	if _, err := s.db.Exec(`INSERT INTO audit(time, token_name, token_kind, action, product, environment, detail, ok) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		formatTime(t), e.Token, e.TokenKind, e.Action, e.Product, e.Environment, e.Detail, ok); err != nil {
		return fmt.Errorf("write the audit log: %w", err)
	}
	return nil
}

// LastAudit returns the newest audit entry of a token, by kind and name;
// nil, nil when there is none.
func (s *Store) LastAudit(kind, name string) (*api.AuditEntry, error) {
	q := `SELECT time, token_name, token_kind, action, product, environment, detail, ok FROM audit
		WHERE token_kind = ? AND token_name = ? ORDER BY id DESC LIMIT 1`
	rows, err := s.db.Query(q, kind, name)
	if err != nil {
		return nil, fmt.Errorf("read the audit log of %s %s: %w", kind, name, err)
	}
	entries, err := scanAudit(rows)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	return &entries[0], nil
}

// AuditEntries lists the audit log, newest first. An empty product or
// environment means all; a limit of 0 or less means no limit.
func (s *Store) AuditEntries(product, environment string, limit int) ([]api.AuditEntry, error) {
	q, args := pairListQuery(`SELECT time, token_name, token_kind, action, product, environment, detail, ok FROM audit`,
		product, environment, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}
	return scanAudit(rows)
}

// scanAudit reads the rows of a query of audit entries and closes them.
func scanAudit(rows *sql.Rows) ([]api.AuditEntry, error) {
	defer func() { _ = rows.Close() }()
	var out []api.AuditEntry
	for rows.Next() {
		var (
			e  api.AuditEntry
			ts string
			ok int
		)
		if err := rows.Scan(&ts, &e.Token, &e.TokenKind, &e.Action, &e.Product, &e.Environment, &e.Detail, &ok); err != nil {
			return nil, err
		}
		var err error
		if e.Time, err = time.Parse(timeFormat, ts); err != nil {
			return nil, fmt.Errorf("audit entry: time: %w", err)
		}
		e.OK = ok != 0
		out = append(out, e)
	}
	return out, rows.Err()
}
