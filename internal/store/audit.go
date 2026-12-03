package store

import (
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

// AuditEntries lists the audit log, newest first. An empty product or
// environment means all; a limit of 0 or less means no limit.
func (s *Store) AuditEntries(product, environment string, limit int) ([]api.AuditEntry, error) {
	rows, err := s.db.Query(`SELECT time, token_name, token_kind, action, product, environment, detail, ok FROM audit
		WHERE (? = '' OR product = ?) AND (? = '' OR environment = ?) ORDER BY id DESC LIMIT ?`,
		product, product, environment, environment, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}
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
		if e.Time, err = time.Parse(timeFormat, ts); err != nil {
			return nil, fmt.Errorf("audit entry: time: %w", err)
		}
		e.OK = ok != 0
		out = append(out, e)
	}
	return out, rows.Err()
}
