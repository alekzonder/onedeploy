package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/state"
)

// RevisionRow is a row of revisions: one state of a pair.
type RevisionRow struct {
	Product, Environment string
	Number               int
	Source, ContentHash  string
	State                *state.State
	Created              time.Time
	By                   string
	DeploymentID         int64 // 0 when no deployment made it
}

const revisionColumns = `product, environment, number, source, content_hash, doc, created, by_name, deployment_id`

func scanRevision(r scanner) (RevisionRow, error) {
	var (
		row     RevisionRow
		doc     string
		created string
		depl    sql.NullInt64
	)
	if err := r.Scan(&row.Product, &row.Environment, &row.Number, &row.Source, &row.ContentHash,
		&doc, &created, &row.By, &depl); err != nil {
		return RevisionRow{}, err
	}
	where := fmt.Sprintf("revision %s/%s %d", row.Product, row.Environment, row.Number)
	var err error
	if row.Created, err = time.Parse(timeFormat, created); err != nil {
		return RevisionRow{}, fmt.Errorf("%s: created: %w", where, err)
	}
	if row.State, err = state.Parse([]byte(doc)); err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", where, err)
	}
	row.DeploymentID = depl.Int64
	return row, nil
}

// AddRevision appends the next revision of the state's pair and makes it the
// desired one, in one transaction. The state it is given is not changed; the
// stored one has Revision and Source set.
func (s *Store) AddRevision(st *state.State, source, by string, deploymentID int64) (RevisionRow, error) {
	what := fmt.Sprintf("store a revision of %s/%s", st.Product, st.Environment)
	tx, err := s.db.Begin()
	if err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(number), 0) + 1 FROM revisions WHERE product = ? AND environment = ?`,
		st.Product, st.Environment).Scan(&n); err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", what, err)
	}
	stored := *st // a shallow copy: only the two fields are set, the maps are not touched
	stored.Revision, stored.Source = n, source
	doc, err := stored.YAML()
	if err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", what, err)
	}
	now := s.now().UTC().Truncate(time.Second)
	var depl any
	if deploymentID != 0 {
		depl = deploymentID
	}
	hash := st.ContentHash()
	if _, err := tx.Exec(`INSERT INTO revisions(`+revisionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		st.Product, st.Environment, n, source, hash, string(doc), now.Format(timeFormat), by, depl); err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", what, err)
	}
	if _, err := tx.Exec(`INSERT INTO environments(product, environment, desired_revision) VALUES (?, ?, ?)
		ON CONFLICT(product, environment) DO UPDATE SET desired_revision = excluded.desired_revision`,
		st.Product, st.Environment, n); err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return RevisionRow{}, fmt.Errorf("%s: %w", what, err)
	}
	return RevisionRow{
		Product: st.Product, Environment: st.Environment, Number: n, Source: source, ContentHash: hash,
		State: &stored, Created: now, By: by, DeploymentID: deploymentID,
	}, nil
}

func (s *Store) oneRevision(what, query string, args ...any) (*RevisionRow, error) {
	row, err := scanRevision(s.db.QueryRow(query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return &row, nil
}

// Revision returns one revision of a pair; nil, nil when absent.
func (s *Store) Revision(product, environment string, number int) (*RevisionRow, error) {
	return s.oneRevision(fmt.Sprintf("revision %d of %s/%s", number, product, environment),
		`SELECT `+revisionColumns+` FROM revisions WHERE product = ? AND environment = ? AND number = ?`,
		product, environment, number)
}

// Desired returns the desired revision of a pair; nil, nil before the first
// apply.
func (s *Store) Desired(product, environment string) (*RevisionRow, error) {
	return s.oneRevision(fmt.Sprintf("the desired revision of %s/%s", product, environment),
		`SELECT `+revisionColumns+` FROM revisions WHERE product = ? AND environment = ? AND number =
		 (SELECT desired_revision FROM environments WHERE product = ? AND environment = ?)`,
		product, environment, product, environment)
}

// Revisions lists the revisions of a pair, newest first. A limit of 0 or
// less means no limit.
func (s *Store) Revisions(product, environment string, limit int) ([]RevisionRow, error) {
	rows, err := s.db.Query(`SELECT `+revisionColumns+` FROM revisions WHERE product = ? AND environment = ? ORDER BY number DESC LIMIT ?`,
		product, environment, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("list the revisions of %s/%s: %w", product, environment, err)
	}
	defer func() { _ = rows.Close() }()
	var out []RevisionRow
	for rows.Next() {
		row, err := scanRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
