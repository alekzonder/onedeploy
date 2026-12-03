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
	res, err := s.db.Exec(`INSERT INTO tasks(agent, kind, request, status, deployment_id, created) VALUES (?, ?, ?, ?, ?, ?)`,
		agent, t.Kind, req, TaskQueued, nullInt64(t.DeploymentID), formatTime(s.now()))
	if err != nil {
		return 0, fmt.Errorf("queue a task for agent %s: %w", agent, err)
	}
	return res.LastInsertId()
}

// NextTask returns the oldest queued task of the agent and marks it sent;
// nil, nil when there is none.
func (s *Store) NextTask(agent string) (*api.Task, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		id  int64
		req string
	)
	err = tx.QueryRow(`SELECT id, request FROM tasks WHERE agent = ? AND status = ? ORDER BY id LIMIT 1`, agent, TaskQueued).Scan(&id, &req)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	var t api.Task
	if err := json.Unmarshal([]byte(req), &t); err != nil {
		return nil, fmt.Errorf("task %d: %w", id, err)
	}
	t.ID = id
	if _, err := tx.Exec(`UPDATE tasks SET status = ?, sent = ? WHERE id = ?`, TaskSent, formatTime(s.now()), id); err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("take a task of agent %s: %w", agent, err)
	}
	return &t, nil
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
	what := fmt.Sprintf("finish task %d", id)
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	err = tx.QueryRow(`SELECT status FROM tasks WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("task %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	if status == TaskDone || status == TaskFailed {
		return false, nil
	}
	res, err := marshalJSON(r)
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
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
