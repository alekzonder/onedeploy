package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

const deploymentColumns = `id, plan_id, product, environment, status, stage, revision, started, finished, by_name, error`

const stepColumns = `seq, stage, agent, service, kind, status, started, finished, error, serves`

// AddDeployment stores a deployment with its steps, sets d.ID and returns
// it. It fails with ErrBusy when the pair has a running deployment.
func (s *Store) AddDeployment(d *api.Deployment) (int64, error) {
	what := fmt.Sprintf("store a deployment of %s/%s", d.Product, d.Environment)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`INSERT INTO deployments(plan_id, product, environment, status, stage, revision, started, finished, by_name, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.PlanID, d.Product, d.Environment, d.Status, d.Stage, d.Revision, formatTime(d.Started),
		formatTimePtr(d.Finished), d.By, d.Error)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return 0, fmt.Errorf("%s: %w", what, ErrBusy)
		}
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, st := range d.Steps {
		if err := upsertStep(tx, id, st, 0); err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	d.ID = id
	return id, nil
}

func upsertStep(tx *sql.Tx, deploymentID int64, st api.Step, taskID int64) error {
	_, err := tx.Exec(`INSERT INTO steps(deployment_id, seq, stage, agent, service, kind, status, task_id, started, finished, error, serves)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(deployment_id, seq) DO UPDATE SET stage = excluded.stage, agent = excluded.agent, service = excluded.service,
		kind = excluded.kind, status = excluded.status, task_id = COALESCE(excluded.task_id, task_id),
		started = excluded.started, finished = excluded.finished, error = excluded.error, serves = excluded.serves`,
		deploymentID, st.Seq, st.Stage, st.Agent, st.Service, st.Kind, st.Status, nullInt64(taskID),
		formatTimePtr(st.Started), formatTimePtr(st.Finished), st.Error, nullableText(st.Serves))
	return err
}

func nullableText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// SetStep inserts or updates the step with st.Seq of a deployment. A taskID
// of 0 keeps the task the step has.
func (s *Store) SetStep(deploymentID int64, st api.Step, taskID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store step %d of deployment %d: %w", st.Seq, deploymentID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := upsertStep(tx, deploymentID, st, taskID); err != nil {
		return fmt.Errorf("store step %d of deployment %d: %w", st.Seq, deploymentID, err)
	}
	return tx.Commit()
}

// StepTask returns the task of a step, 0 when the step has none yet; an
// unknown step is ErrNotFound.
func (s *Store) StepTask(deploymentID int64, seq int) (int64, error) {
	var task sql.NullInt64
	err := s.db.QueryRow(`SELECT task_id FROM steps WHERE deployment_id = ? AND seq = ?`, deploymentID, seq).Scan(&task)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("step %d of deployment %d: %w", seq, deploymentID, ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("read step %d of deployment %d: %w", seq, deploymentID, err)
	}
	return task.Int64, nil
}

func scanDeployment(r scanner) (api.Deployment, error) {
	var (
		d        api.Deployment
		started  string
		finished sql.NullString
	)
	if err := r.Scan(&d.ID, &d.PlanID, &d.Product, &d.Environment, &d.Status, &d.Stage, &d.Revision,
		&started, &finished, &d.By, &d.Error); err != nil {
		return api.Deployment{}, err
	}
	var err error
	if d.Started, err = time.Parse(timeFormat, started); err != nil {
		return api.Deployment{}, fmt.Errorf("deployment %d: started: %w", d.ID, err)
	}
	if d.Finished, err = parseTimePtr(finished); err != nil {
		return api.Deployment{}, fmt.Errorf("deployment %d: finished: %w", d.ID, err)
	}
	return d, nil
}

func (s *Store) steps(deploymentID int64) ([]api.Step, error) {
	rows, err := s.db.Query(`SELECT `+stepColumns+` FROM steps WHERE deployment_id = ? ORDER BY seq`, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("read the steps of deployment %d: %w", deploymentID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []api.Step
	for rows.Next() {
		var (
			st              api.Step
			started, finish sql.NullString
			serves          sql.NullString
		)
		if err := rows.Scan(&st.Seq, &st.Stage, &st.Agent, &st.Service, &st.Kind, &st.Status, &started, &finish, &st.Error, &serves); err != nil {
			return nil, err
		}
		if st.Started, err = parseTimePtr(started); err != nil {
			return nil, fmt.Errorf("deployment %d step %d: started: %w", deploymentID, st.Seq, err)
		}
		if st.Finished, err = parseTimePtr(finish); err != nil {
			return nil, fmt.Errorf("deployment %d step %d: finished: %w", deploymentID, st.Seq, err)
		}
		st.Serves = serves.String
		out = append(out, st)
	}
	return out, rows.Err()
}

// Deployment returns a deployment with its steps; an unknown id is
// ErrNotFound.
func (s *Store) Deployment(id int64) (*api.Deployment, error) {
	d, err := scanDeployment(s.db.QueryRow(`SELECT `+deploymentColumns+` FROM deployments WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("deployment %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read deployment %d: %w", id, err)
	}
	if d.Steps, err = s.steps(id); err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) listDeployments(what, where string, args ...any) ([]api.Deployment, error) {
	rows, err := s.db.Query(`SELECT `+deploymentColumns+` FROM deployments WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	var out []api.Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Deployments lists deployments without their steps, newest first. An empty
// product or environment means all; a limit of 0 or less means no limit.
func (s *Store) Deployments(product, environment string, limit int) ([]api.Deployment, error) {
	return s.listDeployments("the deployments", `(? = '' OR product = ?) AND (? = '' OR environment = ?) ORDER BY id DESC LIMIT ?`,
		product, product, environment, environment, sqlLimit(limit))
}

// RunningDeployments lists the deployments that are running, without steps.
func (s *Store) RunningDeployments() ([]api.Deployment, error) {
	return s.listDeployments("the running deployments", `status = 'running' ORDER BY id`)
}

// UpdateDeployment stores status, stage, revision, finished and error of a
// deployment. An unknown id is ErrNotFound.
func (s *Store) UpdateDeployment(d *api.Deployment) error {
	res, err := s.db.Exec(`UPDATE deployments SET status = ?, stage = ?, revision = ?, finished = ?, error = ? WHERE id = ?`,
		d.Status, d.Stage, d.Revision, formatTimePtr(d.Finished), d.Error, d.ID)
	if err != nil {
		return fmt.Errorf("update deployment %d: %w", d.ID, err)
	}
	return affected(res, fmt.Sprintf("deployment %d", d.ID))
}
