package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrNotFound is returned when a row named by the caller does not exist.
var ErrNotFound = errors.New("not found")

// ErrBusy is returned by AddDeployment and StartDeployment when the pair
// already has a running deployment.
var ErrBusy = errors.New("a deployment of this pair is already running")

func formatTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(timeFormat) }

// formatTimeFine keeps the fraction of the second: when an agent was seen
// must be known more finely than agent_timeout. time.Parse with timeFormat
// reads both forms.
func formatTimeFine(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func formatTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

func parseTimePtr(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid {
		return nil, nil
	}
	t, err := time.Parse(timeFormat, ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// nullInt64 turns 0 into NULL.
func nullInt64(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// affected turns "no row changed" into ErrNotFound naming what.
func affected(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return nil
}
