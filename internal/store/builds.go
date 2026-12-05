package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BuildOutcome is the last known outcome of one build of a product.
type BuildOutcome struct {
	Build, Status string
	Done          bool
	Revision      string // of the report it came from
	Reported      time.Time
}

// BuildReport is the last run report of the builder of a product.
type BuildReport struct {
	Digest            string // sha256 (hex) of the report's bytes
	Received          time.Time
	Revision, Subject string
	Clean, Complete   bool
	BuildsError       string // not empty: the builder could not read the list of builds
	Used              bool   // a release was made by it
}

// MaxBuildOutcomes is how many build outcomes a product keeps at most: a
// report that is not complete adds the builds it names to the ones kept.
const MaxBuildOutcomes = 2000

// TooManyBuildsError is a report that RecordBuildReport refused because
// the product would keep more than MaxBuildOutcomes outcomes; nothing of
// it is stored.
type TooManyBuildsError struct {
	Product string
	Count   int // the outcomes the product would keep
}

func (e *TooManyBuildsError) Error() string {
	return fmt.Sprintf("the report would make %s keep %d build outcomes, at most %d: a complete report replaces them",
		e.Product, e.Count, MaxBuildOutcomes)
}

// RecordBuildReport stores a report in one transaction. A report whose
// Digest is the stored one changes nothing (changed false). Otherwise: a
// complete report without BuildsError first deletes every outcome of the
// product; the outcomes given are upserted with the report's Revision and
// Received; the report replaces the product's row with used = 0. A report
// that would leave more than MaxBuildOutcomes outcomes is refused with a
// *TooManyBuildsError and changes nothing. A report
// with a BuildsError is stored as not clean, whatever Clean says. The
// report's Received keeps the fraction of the second: the report is in
// force for registry.wait from that instant (intake.Decide).
func (s *Store) RecordBuildReport(product string, rep BuildReport, outcomes []BuildOutcome) (changed bool, err error) {
	what := "store the build report of " + product
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var stored string
	err = tx.QueryRow(`SELECT digest FROM build_reports WHERE product = ?`, product).Scan(&stored)
	if err == nil && stored == rep.Digest {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	if rep.Complete && rep.BuildsError == "" {
		if _, err := tx.Exec(`DELETE FROM build_outcomes WHERE product = ?`, product); err != nil {
			return false, fmt.Errorf("%s: %w", what, err)
		}
	}
	for _, o := range outcomes {
		if _, err := tx.Exec(`INSERT INTO build_outcomes(product, build, status, done, revision, reported) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(product, build) DO UPDATE SET status = excluded.status, done = excluded.done,
			revision = excluded.revision, reported = excluded.reported`,
			product, o.Build, o.Status, o.Done, rep.Revision, formatTime(rep.Received)); err != nil {
			return false, fmt.Errorf("%s: %w", what, err)
		}
	}
	var kept int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM build_outcomes WHERE product = ?`, product).Scan(&kept); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	if kept > MaxBuildOutcomes {
		return false, &TooManyBuildsError{Product: product, Count: kept}
	}
	clean := rep.Clean && rep.BuildsError == ""
	if _, err := tx.Exec(`INSERT OR REPLACE INTO build_reports(product, digest, received, revision, subject, clean, complete, builds_error, used)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		product, rep.Digest, formatTimeFine(rep.Received), rep.Revision, rep.Subject, clean, rep.Complete, rep.BuildsError); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return true, nil
}

// BuildOutcomes lists the outcomes of the builds of a product, by build.
func (s *Store) BuildOutcomes(product string) ([]BuildOutcome, error) {
	rows, err := s.db.Query(`SELECT build, status, done, revision, reported FROM build_outcomes WHERE product = ? ORDER BY build`, product)
	if err != nil {
		return nil, fmt.Errorf("list the builds of %s: %w", product, err)
	}
	defer func() { _ = rows.Close() }()
	var out []BuildOutcome
	for rows.Next() {
		var (
			o        BuildOutcome
			reported string
		)
		if err := rows.Scan(&o.Build, &o.Status, &o.Done, &o.Revision, &reported); err != nil {
			return nil, fmt.Errorf("list the builds of %s: %w", product, err)
		}
		if o.Reported, err = time.Parse(timeFormat, reported); err != nil {
			return nil, fmt.Errorf("build %s of %s: reported: %w", o.Build, product, err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// LastBuildReport returns the last report of a product; nil, nil when none.
func (s *Store) LastBuildReport(product string) (*BuildReport, error) {
	var (
		rep      BuildReport
		received string
	)
	err := s.db.QueryRow(`SELECT digest, received, revision, subject, clean, complete, builds_error, used
		FROM build_reports WHERE product = ?`, product).
		Scan(&rep.Digest, &received, &rep.Revision, &rep.Subject, &rep.Clean, &rep.Complete, &rep.BuildsError, &rep.Used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the build report of %s: %w", product, err)
	}
	if rep.Received, err = time.Parse(timeFormat, received); err != nil {
		return nil, fmt.Errorf("build report of %s: received: %w", product, err)
	}
	return &rep, nil
}

// UseBuildReport marks the report of a product as used (a release was made
// by it), only while the stored one has this digest.
func (s *Store) UseBuildReport(product, digest string) error {
	if _, err := s.db.Exec(`UPDATE build_reports SET used = 1 WHERE product = ? AND digest = ?`, product, digest); err != nil {
		return fmt.Errorf("mark the build report of %s used: %w", product, err)
	}
	return nil
}
