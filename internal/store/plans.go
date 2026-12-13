package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

const planColumns = `id, product, environment, source, status, base_revision, target, actions, checks, warnings, created, by_name, deployment_id, auto, retry_of, replaces`

// AddPlan stores a plan, sets p.ID and returns it. A zero Created is the
// store's clock.
func (s *Store) AddPlan(p *api.Plan) (int64, error) {
	what := fmt.Sprintf("store a plan of %s/%s", p.Product, p.Environment)
	target := ""
	if p.Target != nil {
		var err error
		if target, err = marshalJSON(p.Target); err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
	}
	actions, checks, warnings := p.Actions, p.Checks, p.Warnings
	if actions == nil {
		actions = []api.Action{}
	}
	if checks == nil {
		checks = []api.Check{}
	}
	if warnings == nil {
		warnings = []string{}
	}
	var cols [3]string
	for i, v := range []any{actions, checks, warnings} {
		var err error
		if cols[i], err = marshalJSON(v); err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
	}
	if p.Created.IsZero() {
		p.Created = s.now()
	}
	p.Created = p.Created.UTC().Truncate(time.Second)
	res, err := s.db.Exec(`INSERT INTO plans(product, environment, source, status, base_revision, target, actions, checks, warnings, created, by_name, deployment_id, auto, retry_of, replaces)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.Product, p.Environment, p.Source, p.Status, p.BaseRevision, target, cols[0], cols[1], cols[2],
		formatTime(p.Created), p.By, nullInt64(p.DeploymentID), p.Auto, p.RetryOf, p.Replaces)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	if p.ID, err = res.LastInsertId(); err != nil {
		return 0, err
	}
	return p.ID, nil
}

func scanPlan(r scanner) (api.Plan, error) {
	var (
		p                                         api.Plan
		target, actions, checks, warnings, create string
		depl                                      sql.NullInt64
	)
	if err := r.Scan(&p.ID, &p.Product, &p.Environment, &p.Source, &p.Status, &p.BaseRevision,
		&target, &actions, &checks, &warnings, &create, &p.By, &depl, &p.Auto, &p.RetryOf, &p.Replaces); err != nil {
		return api.Plan{}, err
	}
	what := fmt.Sprintf("plan %d", p.ID)
	if target != "" {
		if err := json.Unmarshal([]byte(target), &p.Target); err != nil {
			return api.Plan{}, fmt.Errorf("%s: target: %w", what, err)
		}
	}
	for name, dst := range map[string]struct {
		src string
		to  any
	}{"actions": {actions, &p.Actions}, "checks": {checks, &p.Checks}, "warnings": {warnings, &p.Warnings}} {
		if err := json.Unmarshal([]byte(dst.src), dst.to); err != nil {
			return api.Plan{}, fmt.Errorf("%s: %s: %w", what, name, err)
		}
	}
	var err error
	if p.Created, err = time.Parse(timeFormat, create); err != nil {
		return api.Plan{}, fmt.Errorf("%s: created: %w", what, err)
	}
	p.DeploymentID = depl.Int64
	return p, nil
}

// Plan returns one plan; an unknown id is ErrNotFound.
func (s *Store) Plan(id int64) (*api.Plan, error) {
	p, err := scanPlan(s.db.QueryRow(`SELECT `+planColumns+` FROM plans WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("plan %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read plan %d: %w", id, err)
	}
	return &p, nil
}

// Plans lists plans, newest first. An empty product or environment means
// all; a limit of 0 or less means no limit.
func (s *Store) Plans(product, environment string, limit int) ([]api.Plan, error) {
	q, args := pairListQuery(`SELECT `+planColumns+` FROM plans`, product, environment, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("list the plans: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []api.Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// NewestAutoPlan is the newest plan of automation of the pair, whatever
// its status; nil when automation has built none.
func (s *Store) NewestAutoPlan(product, environment string) (*api.Plan, error) {
	p, err := scanPlan(s.db.QueryRow(`SELECT `+planColumns+` FROM plans WHERE product = ? AND environment = ? AND auto = 1
		ORDER BY id DESC LIMIT 1`, product, environment))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest plan of automation of %s/%s: %w", product, environment, err)
	}
	return &p, nil
}

// ErrPlanStatus is returned, wrapped in a *PlanStatusError, when a plan is
// not in the status a change of status starts from.
var ErrPlanStatus = errors.New("the plan is not in the expected status")

// PlanStatusError says which status a plan was in when a change of status
// needed another one.
type PlanStatusError struct {
	ID     int64
	Status string
}

func (e *PlanStatusError) Error() string { return fmt.Sprintf("plan %d is %s", e.ID, e.Status) }

// Unwrap returns ErrPlanStatus.
func (e *PlanStatusError) Unwrap() error { return ErrPlanStatus }

// MovePlan moves a plan from the status from to the status to, and sets
// its deployment unless deploymentID is 0 (the stored one is kept). A plan
// in another status is a *PlanStatusError and is not changed; an unknown
// id is ErrNotFound.
func (s *Store) MovePlan(id int64, from, to string, deploymentID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("update plan %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := movePlan(tx, id, from, to, deploymentID); err != nil {
		return err
	}
	return tx.Commit()
}

func movePlan(tx *sql.Tx, id int64, from, to string, deploymentID int64) error {
	var cur string
	err := tx.QueryRow(`SELECT status FROM plans WHERE id = ?`, id).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("plan %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read plan %d: %w", id, err)
	}
	if cur != from {
		return &PlanStatusError{ID: id, Status: cur}
	}
	if _, err := tx.Exec(`UPDATE plans SET status = ?, deployment_id = COALESCE(?, deployment_id) WHERE id = ?`,
		to, nullInt64(deploymentID), id); err != nil {
		return fmt.Errorf("update plan %d: %w", id, err)
	}
	return nil
}

// StalePlans makes stale every ready plan of the pair, except one, that
// was built on a revision before revision (the one just recorded): a plan
// built on that revision, or a later one, is still good.
func (s *Store) StalePlans(product, environment string, except int64, revision int) error {
	if _, err := s.db.Exec(`UPDATE plans SET status = 'stale' WHERE product = ? AND environment = ? AND status = 'ready' AND id <> ?
		AND base_revision < ?`, product, environment, except, revision); err != nil {
		return fmt.Errorf("make the plans of %s/%s stale: %w", product, environment, err)
	}
	return nil
}

// SupersedePlans makes every ready plan of the pair that automation built,
// except one, superseded.
func (s *Store) SupersedePlans(product, environment string, except int64) error {
	if _, err := s.db.Exec(`UPDATE plans SET status = 'superseded' WHERE product = ? AND environment = ? AND status = 'ready' AND auto = 1 AND id <> ?`,
		product, environment, except); err != nil {
		return fmt.Errorf("supersede the plans of %s/%s: %w", product, environment, err)
	}
	return nil
}
