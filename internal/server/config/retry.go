package config

import (
	"errors"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

type rawRetry struct {
	Enabled     *bool           `yaml:"enabled"`
	Timeout     *time.Duration  `yaml:"timeout"`
	Intervals   []time.Duration `yaml:"intervals"`
	NotifyAfter *time.Duration  `yaml:"notify_after"`
	RemindEvery *time.Duration  `yaml:"remind_every"`
}

func defaultRetry() api.RetryPolicy {
	return api.RetryPolicy{Enabled: true, Timeout: 12 * time.Hour,
		Intervals:   []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute},
		NotifyAfter: 5 * time.Minute, RemindEvery: time.Hour}
}

func (r rawRetry) policy(p api.RetryPolicy) (api.RetryPolicy, error) {
	if r.Enabled != nil {
		p.Enabled = *r.Enabled
	}
	if r.Timeout != nil {
		p.Timeout = *r.Timeout
	}
	if r.NotifyAfter != nil {
		p.NotifyAfter = *r.NotifyAfter
	}
	if r.RemindEvery != nil {
		p.RemindEvery = *r.RemindEvery
	}
	if r.Intervals != nil {
		p.Intervals = r.Intervals
	}
	if p.Timeout <= 0 || p.NotifyAfter <= 0 || p.RemindEvery <= 0 {
		return p, errors.New("retry: timeout, notify_after and remind_every must be positive")
	}
	if len(p.Intervals) == 0 {
		return p, errors.New("retry.intervals must not be empty")
	}
	for _, d := range p.Intervals {
		if d <= 0 {
			return p, errors.New("retry.intervals must contain only positive durations")
		}
	}
	return p, nil
}
