package store

import (
	"fmt"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

// LogRow is a stored line of the output of a deployment.
type LogRow struct {
	Seq            int // per deployment, from 1
	Time           time.Time
	Agent, Service string
	Text           string
}

// AppendLog stores lines of a deployment under the next seq numbers.
func (s *Store) AppendLog(deploymentID int64, agent, service string, lines []api.LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	what := fmt.Sprintf("store the log of deployment %d", deploymentID)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	var seq int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM logs WHERE deployment_id = ?`, deploymentID).Scan(&seq); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	for _, l := range lines {
		seq++
		if _, err := tx.Exec(`INSERT INTO logs(deployment_id, seq, time, agent, service, text) VALUES (?, ?, ?, ?, ?, ?)`,
			deploymentID, seq, formatTime(l.Time), agent, service, l.Text); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	return tx.Commit()
}

// Log returns the lines of a deployment with seq > after, in order. A limit
// of 0 or less means no limit.
func (s *Store) Log(deploymentID int64, after int, limit int) ([]LogRow, error) {
	rows, err := s.db.Query(`SELECT seq, time, agent, service, text FROM logs WHERE deployment_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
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
		if err := rows.Scan(&r.Seq, &ts, &r.Agent, &r.Service, &r.Text); err != nil {
			return nil, err
		}
		if r.Time, err = time.Parse(timeFormat, ts); err != nil {
			return nil, fmt.Errorf("log of deployment %d line %d: %w", deploymentID, r.Seq, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
