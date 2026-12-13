package api

import "time"

// RetryPolicy is frozen when the deployment starts. Durations are nanoseconds.
type RetryPolicy struct {
	Enabled     bool            `json:"enabled"`
	Timeout     time.Duration   `json:"timeout"`
	Intervals   []time.Duration `json:"intervals"`
	NotifyAfter time.Duration   `json:"notify_after"`
	RemindEvery time.Duration   `json:"remind_every"`
}

// UnitProgress describes one service or slot on one agent.
type UnitProgress struct {
	Agent   string `json:"agent"`
	Service string `json:"service"`
	Slot    string `json:"slot,omitempty"`
	Version string `json:"version,omitempty"`
	// Status is ready, failed, pending or unknown.
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Serving int    `json:"serving"`
	Wanted  int    `json:"wanted"`
	// Changed means that the agent confirmed progress on an approved change.
	Changed bool `json:"changed"`
}

// Attempt records a prior attempt of the same deployment.
type Attempt struct {
	Number   int       `json:"number"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Error    string    `json:"error,omitempty"`
	Steps    []Step    `json:"steps,omitempty"`
}

// Recovery belongs to one deployment. The current steps remain on the deployment.
type Recovery struct {
	AttemptFinished *time.Time     `json:"attempt_finished,omitempty"`
	Checking        bool           `json:"checking,omitempty"`
	NextNotice      *time.Time     `json:"next_notice,omitempty"`
	NotifiedKey     string         `json:"notified_key,omitempty"`
	KeepHold        bool           `json:"keep_hold,omitempty"`
	Policy          RetryPolicy    `json:"policy"`
	Attempt         int            `json:"attempt"`
	Started         time.Time      `json:"started"`
	FirstFailure    *time.Time     `json:"first_failure,omitempty"`
	Deadline        *time.Time     `json:"deadline,omitempty"`
	NextAttempt     *time.Time     `json:"next_attempt,omitempty"`
	PausedAt        *time.Time     `json:"paused_at,omitempty"`
	LastNotified    *time.Time     `json:"last_notified,omitempty"`
	LastError       string         `json:"last_error,omitempty"`
	PauseBy         string         `json:"pause_by,omitempty"`
	PauseReason     string         `json:"pause_reason,omitempty"`
	Units           []UnitProgress `json:"units,omitempty"`
	History         []Attempt      `json:"history,omitempty"`
}
