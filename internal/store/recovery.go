package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/alekzonder/onedeploy/internal/api"
)

func recoveryJSON(r *api.Recovery) (string, error) {
	if r == nil {
		return "", nil
	}
	snapshot := *r
	snapshot.History = nil
	return marshalJSON(snapshot)
}

func (s *Store) attempts(id int64) ([]api.Attempt, error) {
	rows, err := s.db.Query("SELECT attempt FROM deployment_attempts WHERE deployment_id=? ORDER BY number", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []api.Attempt
	for rows.Next() {
		var raw string
		var a api.Attempt
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func saveRecovery(tx *sql.Tx, d *api.Deployment) error {
	raw, err := recoveryJSON(d.Recovery)
	if err != nil {
		return err
	}
	res, err := tx.Exec("UPDATE deployments SET recovery=? WHERE id=? AND status='running'", raw, d.ID)
	if err != nil {
		return err
	}
	return affected(res, fmt.Sprintf("running deployment %d", d.ID))
}

// SaveRecovery swaps the steps and archives the preceding attempt in one commit.
func (s *Store) SaveRecovery(d *api.Deployment, reset bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := saveRecovery(tx, d); err != nil {
		return err
	}
	if reset {
		if d.Recovery.Checking {
			history := d.Recovery.History
			last := history[len(history)-1]
			raw, err := marshalJSON(last)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO deployment_attempts VALUES(?,?,?)", d.ID, last.Number, raw); err != nil {
				return err
			}
		}
		if _, err = tx.Exec("DELETE FROM steps WHERE deployment_id=?", d.ID); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE deployments SET stage=? WHERE id=?", d.Stage, d.ID); err != nil {
			return err
		}
		for _, st := range d.Steps {
			if err := upsertStep(tx, d.ID, st, 0); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// PauseDeployment keeps the automation hold and the retry clock consistent.
func (s *Store) PauseDeployment(d *api.Deployment, pause bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	r := d.Recovery
	if pause || !r.KeepHold {
		changed, err := setHold(tx, d.Product, d.Environment, pause, r.PauseBy, r.PauseReason)
		if err != nil {
			return err
		}
		r.KeepHold = pause && !changed
	}
	if err := saveRecovery(tx, d); err != nil {
		return err
	}
	return tx.Commit()
}

func checkRetry(tx *sql.Tx, d *api.Deployment) error {
	if d.RetryOf == 0 {
		return nil
	}
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM deployments WHERE id=? AND product=? AND environment=? AND status='failed')
 AND NOT EXISTS (SELECT 1 FROM deployments WHERE id>? AND product=? AND environment=? AND status='applied')`,
		d.RetryOf, d.Product, d.Environment, d.RetryOf, d.Product, d.Environment).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrBaseChanged
	}
	return nil
}

var ErrUnconfirmed = errors.New("waiting for agent confirmation")

func checkFences(tx *sql.Tx, product, env string) error {
	var agent string
	var id int64
	err := tx.QueryRow(`SELECT agent,id FROM tasks WHERE unconfirmed=1 AND json_extract(request,'$.product')=? AND json_extract(request,'$.environment')=? LIMIT 1`, product, env).Scan(&agent, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("agent %s has not confirmed completion of task %d: %w: %w", agent, id, ErrBusy, ErrUnconfirmed)
}

func closeReplaced(tx *sql.Tx, d *api.Deployment) error {
	res, err := tx.Exec(`UPDATE deployments SET status='superseded',finished=?, recovery=json_remove(recovery,'$.next_attempt','$.next_notice','$.paused_at')
 WHERE id=? AND status='running' AND product=? AND environment=? AND recovery<>''
 AND NOT EXISTS(SELECT 1 FROM steps WHERE deployment_id=? AND status='running')`, formatTime(d.Started), d.Replaces, d.Product, d.Environment, d.Replaces)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrBusy
	}
	if _, err = tx.Exec("UPDATE steps SET status='skipped' WHERE deployment_id=? AND status='pending'", d.Replaces); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE plans SET status='superseded' WHERE id=(SELECT plan_id FROM deployments WHERE id=?) AND status='applying'", d.Replaces)
	return err
}

func stopIssued(tx *sql.Tx, d *api.Deployment) error {
	if d.Recovery == nil || d.Status != "failed" {
		return nil
	}
	res, err := marshalJSON(api.TaskResult{Error: d.Error})
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE tasks SET status='failed',result=?,finished=? WHERE deployment_id=? AND status IN ('queued','sent')`, res, formatTimePtr(d.Finished), d.ID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE steps SET status='failed',error=?,finished=? WHERE deployment_id=? AND status='running'`, d.Error, formatTimePtr(d.Finished), d.ID)
	return err
}

// A hello can replace the approved executor between the last agent probe
// and the commit. Serialize that final identity check with registration.
func confirmAgents(tx *sql.Tx, d *api.Deployment) error {
	if d.Recovery == nil || d.Status != "applied" {
		return nil
	}
	var agent string
	err := tx.QueryRow(`SELECT json_extract(a.value,'$.agent')
 FROM plans p, json_each(p.actions) a
 LEFT JOIN agents host ON host.name=json_extract(a.value,'$.agent')
 WHERE p.id=? AND json_extract(a.value,'$.instance') IS NOT NULL
 AND (host.instance IS NOT json_extract(a.value,'$.instance') OR host.disabled=1) LIMIT 1`, d.PlanID).Scan(&agent)
	if errors.Is(err, sql.ErrNoRows) {
		return checkFences(tx, d.Product, d.Environment)
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("agent %s changed before success was recorded", agent)
}
