package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/alekzonder/onedeploy/internal/api"
)

// Statuses of a task.
const (
	TaskQueued = "queued"
	TaskSent   = "sent"
	TaskDone   = "done"
	TaskFailed = "failed"
)

// AddTask queues a task for an agent and returns its id.
func (s *Store) AddTask(agent string, t api.Task) (int64, error) {
	t.ID = 0
	req, err := marshalJSON(t)
	if err != nil {
		return 0, fmt.Errorf("queue a task for agent %s: %w", agent, err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if t.Instance != "" && t.DeploymentID != 0 {
		var id int64
		err = tx.QueryRow(`SELECT id FROM tasks WHERE unconfirmed=1 AND agent=? AND json_extract(request,'$.product')=? AND json_extract(request,'$.environment')=? AND json_extract(request,'$.service')=? AND coalesce(json_extract(request,'$.slot'),'')=? LIMIT 1`, agent, t.Product, t.Environment, t.Service, t.Slot).Scan(&id)
		if err == nil {
			return 0, fmt.Errorf("agent %s has not confirmed completion of task %d", agent, id)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	res, err := tx.Exec(`INSERT INTO tasks(agent, kind, request, status, deployment_id, created) VALUES (?, ?, ?, ?, ?, ?)`,
		agent, t.Kind, req, TaskQueued, nullInt64(t.DeploymentID), formatTime(s.now()))
	if err != nil {
		return 0, fmt.Errorf("queue a task for agent %s: %w", agent, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// NextTask returns the oldest eligible queued task of the agent and marks it sent;
// nil, nil when there is none.
func (s *Store) NextTask(agent string) (*api.Task, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	defer func() { _ = tx.Rollback() }()
	t, err := s.eligibleTask(tx, agent)
	if err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	if t == nil {
		return nil, nil
	}
	if _, err := tx.Exec(`UPDATE tasks SET status = ?, sent = ?,unconfirmed=? WHERE id = ?`, TaskSent, formatTime(s.now()), t.DeploymentID != 0 && t.Instance != "", t.ID); err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	return t, nil
}

// Check the persisted clock under the same write lock as handoff. On restart
// the agent can poll before the deployer has expired its overdue attempts.
func (s *Store) eligibleTask(tx *sql.Tx, agent string) (*api.Task, error) {
	rows, err := tx.Query(`SELECT t.id,t.request,coalesce(d.recovery,'')
 FROM tasks t LEFT JOIN deployments d ON d.id=t.deployment_id
 WHERE t.agent=? AND t.status=? AND (d.recovery IS NULL OR d.recovery='' OR d.status='running')
 ORDER BY t.id`, agent, TaskQueued)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var req, raw string
		if err := rows.Scan(&id, &req, &raw); err != nil {
			return nil, err
		}
		var t api.Task
		if err := json.Unmarshal([]byte(req), &t); err != nil {
			return nil, fmt.Errorf("task %d: %w", id, err)
		}
		if raw != "" {
			var r api.Recovery
			if err := json.Unmarshal([]byte(raw), &r); err != nil {
				return nil, fmt.Errorf("task %d recovery: %w", id, err)
			}
			if r.PausedAt != nil || r.Deadline != nil && !s.now().Before(*r.Deadline) {
				continue
			}
		}
		t.ID = id
		return &t, nil
	}
	return nil, rows.Err()
}

// TaskRow is a task as stored: its request, the agent it is for, its status.
type TaskRow struct {
	ID     int64
	Agent  string
	Status string   // TaskQueued, TaskSent, TaskDone or TaskFailed
	Task   api.Task // the request, with ID set
}

// Task returns one task. An unknown id is ErrNotFound.
func (s *Store) Task(id int64) (*TaskRow, error) {
	row := TaskRow{ID: id}
	var req string
	err := s.db.QueryRow(`SELECT agent, status, request FROM tasks WHERE id = ?`, id).Scan(&row.Agent, &row.Status, &req)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("task %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read task %d: %w", id, err)
	}
	if err := json.Unmarshal([]byte(req), &row.Task); err != nil {
		return nil, fmt.Errorf("task %d: %w", id, err)
	}
	row.Task.ID = id
	return &row, nil
}

// RunningTask returns the oldest task sent to the agent that has not
// ended: what the agent runs now (an agent runs one task at a time); nil
// when there is none.
func (s *Store) RunningTask(agent string) (*TaskRow, error) {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM tasks WHERE agent = ? AND status = ? ORDER BY id LIMIT 1`, agent, TaskSent).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the running task of agent %s: %w", agent, err)
	}
	return s.Task(id)
}

// FinishTask stores the result of a task. first is false when the task was
// already finished (done, or failed by expiry): the stored result stays. An
// unknown id is ErrNotFound.
func (s *Store) FinishTask(id int64, r api.TaskResult) (first bool, err error) {
	return s.finishTask(id, r, true)
}

// FailTask records a failure on the master. The agent may still be working.
func (s *Store) FailTask(id int64, r api.TaskResult) (bool, error) {
	return s.finishTask(id, r, false)
}

func (s *Store) finishTask(id int64, r api.TaskResult, confirmed bool) (bool, error) {
	what := fmt.Sprintf("finish task %d", id)
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var status, kind, agent, request string
	err = tx.QueryRow(`SELECT status,kind,agent,request FROM tasks WHERE id=?`, id).Scan(&status, &kind, &agent, &request)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("task %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	res, err := marshalJSON(r)
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	if status == TaskDone || status == TaskFailed {
		if !confirmed {
			return false, nil
		}
		if err := s.lateResult(tx, id, agent, request, res, r.OK); err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	if confirmed {
		// Only a successful guarded command from the same serial executor proves
		// that it has finished its earlier tasks, even after losing its journal.
		if status == TaskSent && r.OK && kind == "status" {
			if _, err := tx.Exec(`UPDATE tasks SET unconfirmed=0 WHERE unconfirmed=1 AND agent=? AND id<? AND json_extract(request,'$.instance')=json_extract(?3,'$.instance')
 AND json_extract(request,'$.product')=json_extract(?3,'$.product')
 AND json_extract(request,'$.environment')=json_extract(?3,'$.environment')
 AND json_extract(request,'$.service')=json_extract(?3,'$.service')
 AND json_extract(request,'$.slot') IS json_extract(?3,'$.slot')`, agent, id, request); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec("UPDATE tasks SET unconfirmed=0 WHERE id=?", id); err != nil {
			return false, err
		}
	}
	final := TaskFailed
	if r.OK {
		final = TaskDone
	}
	if _, err := tx.Exec(`UPDATE tasks SET status = ?, result = ?, finished = ? WHERE id = ?`, final, res, formatTime(s.now()), id); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return true, nil
}

// TaskResult returns the result of a task, nil until it is finished, and its
// status. An unknown id is ErrNotFound.
func (s *Store) TaskResult(id int64) (*api.TaskResult, string, error) {
	var (
		status string
		res    sql.NullString
	)
	err := s.db.QueryRow(`SELECT status, result FROM tasks WHERE id = ?`, id).Scan(&status, &res)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("task %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, "", fmt.Errorf("read the result of task %d: %w", id, err)
	}
	if !res.Valid {
		return nil, status, nil
	}
	var r api.TaskResult
	if err := json.Unmarshal([]byte(res.String), &r); err != nil {
		return nil, "", fmt.Errorf("task %d: result: %w", id, err)
	}
	return &r, status, nil
}

func (s *Store) expire(where string, reason string, args ...any) error {
	res, err := marshalJSON(api.TaskResult{OK: false, Error: reason})
	if err != nil {
		return err
	}
	all := append([]any{TaskFailed, res, formatTime(s.now()), TaskQueued, TaskSent}, args...)
	if _, err := s.db.Exec(`UPDATE tasks SET status = ?, result = ?, finished = ? WHERE status IN (?, ?)`+where, all...); err != nil {
		return fmt.Errorf("expire tasks: %w", err)
	}
	return nil
}

// ExpireTasks fails the queued and sent tasks of an agent with the reason.
func (s *Store) ExpireTasks(agent string, reason string) error {
	return s.expire(` AND agent = ?`, reason, agent)
}

// ExpireOrphanTasks fails the queued and sent tasks that belong to no
// deployment (checks of plans): nobody waits for them after a restart.
func (s *Store) ExpireOrphanTasks(reason string) error {
	return s.expire(` AND deployment_id IS NULL`, reason)
}

// A late reply closes the fence and is recorded once. The result consumed
// by the deployment must stay exactly as it was at the time of expiry.
func (s *Store) lateResult(tx *sql.Tx, id int64, agent, request, res string, ok bool) error {
	result, err := tx.Exec("UPDATE tasks SET unconfirmed=0,late_result=? WHERE id=? AND unconfirmed=1", res, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	var task api.Task
	if err := json.Unmarshal([]byte(request), &task); err != nil {
		return err
	}
	line := api.LogLine{Time: s.now(), Text: fmt.Sprintf("late result of task %d: ok=%t (deployment outcome unchanged)", id, ok)}
	return appendLogTx(tx, task.DeploymentID, agent, task.Service, task.Slot, []api.LogLine{line})
}
