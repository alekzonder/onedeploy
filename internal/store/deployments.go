package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/alekzonder/onedeploy/internal/api"
)

const deploymentColumns = `id, plan_id, product, environment, status, stage, revision, started, finished, by_name, error, recovery, replaces, replaced_by, retry_of`

const stepColumns = `seq, stage, agent, service, slot, kind, status, started, finished, error, serves, COALESCE(task_id,0)`

// AddDeployment stores a deployment with its steps, sets d.ID and returns
// it. It fails with ErrBusy when the pair has a running deployment.
func (s *Store) AddDeployment(d *api.Deployment) (int64, error) {
	what := fmt.Sprintf("store a deployment of %s/%s", d.Product, d.Environment)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := insertDeployment(tx, d)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	d.ID = id
	return id, nil
}

// isUnique reports whether the driver said a unique constraint failed.
func isUnique(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// ErrBaseChanged is returned by StartDeployment when the desired revision
// of the pair is no longer the one the plan was made against; the plan was
// made stale.
var ErrBaseChanged = errors.New("the desired revision changed since the plan was made")

// ErrHeld is returned by StartAutomatic when the pair is on hold; nothing
// was changed.
var ErrHeld = errors.New("the environment is on hold")

// StartDeployment starts applying the plan d.PlanID, in one transaction:
// the plan must be ready (else a *PlanStatusError), the pair's desired
// revision must be the plan's base revision, 0 when there is none (else
// the plan is made stale and ErrBaseChanged is returned), no deployment of
// the pair may run (ErrBusy); then the deployment is stored with its
// steps and the plan becomes applying. It sets d.ID, d.Product and
// d.Environment from the plan. An unknown plan is ErrNotFound.
func (s *Store) StartDeployment(d *api.Deployment) (int64, error) {
	id, _, err := s.StartDeploymentWithHold(d, nil)
	return id, err
}

// StartDeploymentWithHold is StartDeployment that, when hold is not nil
// and the deployment really starts, puts the pair on hold in the same
// transaction (a pair already on hold keeps its first holder and reason).
// A refused start sets no hold. held reports whether this call put the
// pair on hold: false when hold is nil or the pair was on hold already.
func (s *Store) StartDeploymentWithHold(d *api.Deployment, hold *Hold) (id int64, held bool, err error) {
	return s.startDeployment(d, hold, false)
}

// StartAutomatic is StartDeployment for automation: a pair on hold is
// refused with ErrHeld in the same transaction, before anything changes,
// so that a hold set while automation built its plan wins. It sets no
// hold.
func (s *Store) StartAutomatic(d *api.Deployment) (int64, error) {
	id, _, err := s.startDeployment(d, nil, true)
	return id, err
}

func (s *Store) startDeployment(d *api.Deployment, hold *Hold, refuseHeld bool) (id int64, held bool, err error) {
	what := fmt.Sprintf("start a deployment of plan %d", d.PlanID)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		status string
		base   int
	)
	err = tx.QueryRow(`SELECT product, environment, status, base_revision FROM plans WHERE id = ?`, d.PlanID).
		Scan(&d.Product, &d.Environment, &status, &base)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("plan %d: %w", d.PlanID, ErrNotFound)
	}
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", what, err)
	}
	if status != "ready" {
		return 0, false, &PlanStatusError{ID: d.PlanID, Status: status}
	}
	var (
		desired int
		onHold  bool
	)
	err = tx.QueryRow(`SELECT desired_revision, hold FROM environments WHERE product = ? AND environment = ?`, d.Product, d.Environment).
		Scan(&desired, &onHold)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("%s: %w", what, err)
	}
	if refuseHeld && onHold {
		return 0, false, fmt.Errorf("%s/%s: %w", d.Product, d.Environment, ErrHeld)
	}
	if desired != base {
		if err := movePlan(tx, d.PlanID, "ready", "stale", 0); err != nil {
			return 0, false, err
		}
		if err := tx.Commit(); err != nil {
			return 0, false, fmt.Errorf("%s: %w", what, err)
		}
		return 0, false, fmt.Errorf("plan %d: %w", d.PlanID, ErrBaseChanged)
	}
	if err = checkRetry(tx, d); err != nil {
		return 0, false, err
	}
	if err = checkFences(tx, d.Product, d.Environment); err != nil {
		return 0, false, err
	}
	if d.Replaces != 0 {
		if err = closeReplaced(tx, d); err != nil {
			return 0, false, err
		}
	}
	id, err = insertDeployment(tx, d)
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", what, err)
	}
	if d.Replaces != 0 {
		if _, err = tx.Exec("UPDATE deployments SET replaced_by=? WHERE id=?", id, d.Replaces); err != nil {
			return 0, false, err
		}
	}
	if err := movePlan(tx, d.PlanID, "ready", "applying", id); err != nil {
		return 0, false, err
	}
	if hold != nil {
		if held, err = setHold(tx, d.Product, d.Environment, true, hold.By, hold.Reason); err != nil {
			return 0, false, fmt.Errorf("%s: %w", what, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("%s: %w", what, err)
	}
	d.ID = id
	return id, held, nil
}

// FinishDeployment stores the end of a deployment (status, stage,
// revision, finished, error) and moves its plan from applying to
// planStatus, in one transaction. A plan that is no longer applying is
// left as it is. An unknown deployment is ErrNotFound.
func (s *Store) FinishDeployment(d *api.Deployment, planStatus string) error {
	what := fmt.Sprintf("finish deployment %d", d.ID)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := confirmAgents(tx, d); err != nil {
		return err
	}
	if err := stopIssued(tx, d); err != nil {
		return err
	}
	raw, err := recoveryJSON(d.Recovery)
	if err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE deployments SET status = ?, stage = ?, revision = ?, finished = ?, error = ?, recovery=? WHERE id = ? AND (status='running' OR status=?)`,
		d.Status, d.Stage, d.Revision, formatTimePtr(d.Finished), d.Error, raw, d.ID, d.Status)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := affected(res, fmt.Sprintf("deployment %d", d.ID)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE plans SET status = ? WHERE id = (SELECT plan_id FROM deployments WHERE id = ?) AND status = 'applying'`,
		planStatus, d.ID); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// DeploymentTasks lists the tasks of a deployment, oldest first.
func (s *Store) DeploymentTasks(deploymentID int64) ([]TaskRow, error) {
	rows, err := s.db.Query(`SELECT id, agent, status, request FROM tasks WHERE deployment_id = ? ORDER BY id`, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("list the tasks of deployment %d: %w", deploymentID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []TaskRow
	for rows.Next() {
		var (
			row TaskRow
			req string
		)
		if err := rows.Scan(&row.ID, &row.Agent, &row.Status, &req); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(req), &row.Task); err != nil {
			return nil, fmt.Errorf("task %d: %w", row.ID, err)
		}
		row.Task.ID = row.ID
		out = append(out, row)
	}
	return out, rows.Err()
}

// StepTasks returns the tasks the steps of a deployment hold, by seq;
// steps without a task are absent.
func (s *Store) StepTasks(deploymentID int64) (map[int]int64, error) {
	rows, err := s.db.Query(`SELECT seq, task_id FROM steps WHERE deployment_id = ? AND task_id IS NOT NULL`, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("read the tasks of the steps of deployment %d: %w", deploymentID, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int]int64{}
	for rows.Next() {
		var (
			seq  int
			task int64
		)
		if err := rows.Scan(&seq, &task); err != nil {
			return nil, err
		}
		out[seq] = task
	}
	return out, rows.Err()
}

// insertDeployment stores a deployment and its steps; ErrBusy when the
// pair has a running deployment.
func insertDeployment(tx *sql.Tx, d *api.Deployment) (int64, error) {
	raw, err := recoveryJSON(d.Recovery)
	if err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO deployments(plan_id, product, environment, status, stage, revision, started, finished, by_name, error, recovery, replaces, retry_of)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.PlanID, d.Product, d.Environment, d.Status, d.Stage, d.Revision, formatTime(d.Started),
		formatTimePtr(d.Finished), d.By, d.Error, raw, d.Replaces, d.RetryOf)
	if isUnique(err) {
		return 0, ErrBusy
	}
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, st := range d.Steps {
		if err := upsertStep(tx, id, st, 0); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func upsertStep(tx *sql.Tx, deploymentID int64, st api.Step, taskID int64) error {
	_, err := tx.Exec(`INSERT INTO steps(deployment_id, seq, stage, agent, service, slot, kind, status, task_id, started, finished, error, serves)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(deployment_id, seq) DO UPDATE SET stage = excluded.stage, agent = excluded.agent, service = excluded.service, slot = excluded.slot,
		kind = excluded.kind, status = excluded.status, task_id = COALESCE(excluded.task_id, task_id),
		started = excluded.started, finished = excluded.finished, error = excluded.error, serves = excluded.serves`,
		deploymentID, st.Seq, st.Stage, st.Agent, st.Service, st.Slot, st.Kind, st.Status, nullInt64(taskID),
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
		d            api.Deployment
		started, raw string
		finished     sql.NullString
	)
	if err := r.Scan(&d.ID, &d.PlanID, &d.Product, &d.Environment, &d.Status, &d.Stage, &d.Revision,
		&started, &finished, &d.By, &d.Error, &raw, &d.Replaces, &d.ReplacedBy, &d.RetryOf); err != nil {
		return api.Deployment{}, err
	}
	var err error
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), &d.Recovery); err != nil {
			return api.Deployment{}, err
		}
	}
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
		if err := rows.Scan(&st.Seq, &st.Stage, &st.Agent, &st.Service, &st.Slot, &st.Kind, &st.Status, &started, &finish, &st.Error, &serves, &st.TaskID); err != nil {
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
	if d.Recovery != nil && d.Recovery.Attempt > 1 {
		if d.Recovery.History, err = s.attempts(id); err != nil {
			return nil, err
		}
	}
	if d.Steps, err = s.steps(id); err != nil {
		return nil, err
	}
	return &d, nil
}

// listDeployments runs a query that starts with
// "SELECT deploymentColumns FROM deployments".
func (s *Store) listDeployments(what, query string, args ...any) ([]api.Deployment, error) {
	rows, err := s.db.Query(query, args...)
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
	q, args := pairListQuery(`SELECT `+deploymentColumns+` FROM deployments`, product, environment, limit)
	return s.listDeployments("the deployments", q, args...)
}

// RunningDeployments lists the deployments that are running, without steps.
func (s *Store) RunningDeployments() ([]api.Deployment, error) {
	return s.listDeployments("the running deployments", `SELECT `+deploymentColumns+` FROM deployments WHERE status = 'running' ORDER BY id`)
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
