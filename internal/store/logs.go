package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// LogRow is a stored line of the output of a deployment.
type LogRow struct {
	Seq                  int // per deployment, from 1
	Time                 time.Time
	Agent, Service, Slot string
	Text                 string
}

// ErrTaskEnded is returned by AppendTaskLog for a task that has ended
// (done or failed): its log is closed.
var ErrTaskEnded = errors.New("the task has ended")

// AppendLog stores lines of a deployment under the next seq numbers.
func (s *Store) AppendLog(deploymentID int64, agent, service, slot string, lines []api.LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	what := fmt.Sprintf("store the log of deployment %d", deploymentID)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := appendLogTx(tx, deploymentID, agent, service, slot, lines); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return tx.Commit()
}

func appendLogTx(tx *sql.Tx, deploymentID int64, agent, service, slot string, lines []api.LogLine) error {
	var seq int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM logs WHERE deployment_id = ?`, deploymentID).Scan(&seq); err != nil {
		return err
	}
	for _, l := range lines {
		seq++
		if _, err := tx.Exec(`INSERT INTO logs(deployment_id, seq, time, agent, service, slot, text) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			deploymentID, seq, formatTime(l.Time), agent, service, slot, l.Text); err != nil {
			return err
		}
	}
	return nil
}

// AppendTaskLog takes a batch of log lines of a task whose first line has
// the number first within the task (from 1; 0 is the next line). Lines the
// master already has (numbers below the next one expected) are ignored, a
// gap is accepted. The new lines of a task of a deployment are stored in
// the deployment's log with the task's agent, service and slot; they are
// returned. A task that has ended is ErrTaskEnded, an unknown one
// ErrNotFound.
func (s *Store) AppendTaskLog(taskID int64, first int, lines []api.LogLine) ([]api.LogLine, error) {
	what := fmt.Sprintf("store the log of task %d", taskID)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		agent, status, req string
		dep                sql.NullInt64
		next               int
	)
	err = tx.QueryRow(`SELECT agent, status, request, deployment_id, log_next FROM tasks WHERE id = ?`, taskID).
		Scan(&agent, &status, &req, &dep, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("task %d: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if status == TaskDone || status == TaskFailed {
		return nil, fmt.Errorf("task %d: %w", taskID, ErrTaskEnded)
	}
	if first <= 0 {
		first = next
	}
	fresh := lines
	if skip := next - first; skip > 0 {
		fresh = lines[min(skip, len(lines)):]
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	if dep.Valid {
		var t api.Task
		if err := json.Unmarshal([]byte(req), &t); err != nil {
			return nil, fmt.Errorf("task %d: %w", taskID, err)
		}
		if err := appendLogTx(tx, dep.Int64, agent, t.Service, t.Slot, fresh); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
	}
	if _, err := tx.Exec(`UPDATE tasks SET log_next = ? WHERE id = ?`, first+len(lines), taskID); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return fresh, nil
}

// Log returns the lines of a deployment with seq > after, in order. A limit
// of 0 or less means no limit.
func (s *Store) Log(deploymentID int64, after int, limit int) ([]LogRow, error) {
	rows, err := s.db.Query(`SELECT seq, time, agent, service, slot, text FROM logs WHERE deployment_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
		deploymentID, after, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("read the log of deployment %d: %w", deploymentID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []LogRow
	for rows.Next() {
		var (
			r  LogRow
			ts string
		)
		if err := rows.Scan(&r.Seq, &ts, &r.Agent, &r.Service, &r.Slot, &r.Text); err != nil {
			return nil, err
		}
		if r.Time, err = time.Parse(timeFormat, ts); err != nil {
			return nil, fmt.Errorf("log of deployment %d line %d: %w", deploymentID, r.Seq, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LogTail returns the last n lines of a deployment's log about one agent,
// service and slot, oldest first.
func (s *Store) LogTail(deploymentID int64, agent, service, slot string, n int) ([]LogRow, error) {
	rows, err := s.db.Query(`SELECT seq, time, agent, service, slot, text FROM logs WHERE deployment_id = ? AND agent = ? AND service = ? AND slot = ?
		ORDER BY seq DESC LIMIT ?`, deploymentID, agent, service, slot, n)
	if err != nil {
		return nil, fmt.Errorf("read the log of deployment %d: %w", deploymentID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []LogRow
	for rows.Next() {
		var (
			r  LogRow
			ts string
		)
		if err := rows.Scan(&r.Seq, &ts, &r.Agent, &r.Service, &r.Slot, &r.Text); err != nil {
			return nil, err
		}
		if r.Time, err = time.Parse(timeFormat, ts); err != nil {
			return nil, fmt.Errorf("log of deployment %d line %d: %w", deploymentID, r.Seq, err)
		}
		out = append(out, r)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

// defaultRetentionBatch is how many rows one statement of retention
// deletes: the database's one connection is not held for long.
const defaultRetentionBatch = 5000

// retentionBatch is defaultRetentionBatch; tests make it small.
var retentionBatch = defaultRetentionBatch

// retentionPause is the pause between two batches, so that other work
// gets the connection.
const retentionPause = 10 * time.Millisecond

// finishedBefore selects the deployments that finished before the
// parameter.
const finishedBefore = `SELECT id FROM deployments WHERE status != 'running' AND finished IS NOT NULL AND finished < ?`

// DeleteLogsBefore deletes the log lines of the deployments that finished
// before t, in batches; it returns how many it deleted. The deployments
// and their steps stay.
func (s *Store) DeleteLogsBefore(t time.Time) (int64, error) {
	cutoff := formatTime(t)
	return s.deleteBatches("delete old logs", `DELETE FROM logs WHERE rowid IN (SELECT rowid FROM logs
		WHERE deployment_id IN (`+finishedBefore+`) LIMIT ?)`, cutoff)
}

// DeleteTasksBefore deletes the tasks that ended (done or failed) before t
// and belong to no deployment or to one that finished before t, in
// batches; it returns how many it deleted. A task that has not ended, or
// belongs to a deployment that runs, stays whatever its age.
func (s *Store) DeleteTasksBefore(t time.Time) (int64, error) {
	cutoff := formatTime(t)
	return s.deleteBatches("delete old tasks", `DELETE FROM tasks WHERE id IN (SELECT id FROM tasks
		WHERE unconfirmed=0 AND status IN ('`+TaskDone+`', '`+TaskFailed+`') AND finished IS NOT NULL AND finished < ?
		AND (deployment_id IS NULL OR deployment_id IN (`+finishedBefore+`)) LIMIT ?)`, cutoff, cutoff)
}

// deleteBatches runs a DELETE whose last parameter is the batch size until
// it deletes fewer rows than that, pausing between batches.
func (s *Store) deleteBatches(what, query string, args ...any) (int64, error) {
	var total int64
	for {
		res, err := s.db.Exec(query, append(slices.Clone(args), retentionBatch)...)
		if err != nil {
			return total, fmt.Errorf("%s: %w", what, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("%s: %w", what, err)
		}
		total += n
		if n < int64(retentionBatch) {
			return total, nil
		}
		time.Sleep(retentionPause)
	}
}
