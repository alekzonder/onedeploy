package config

import (
	"slices"
	"testing"
	"time"
)

func TestRetryPolicy(t *testing.T) {
	const base = "tls: off\nproducts:\n  app:\n    environments:\n      test: {}\n"
	c, err := parse([]byte(base), ".")
	if err != nil {
		t.Fatal(err)
	}
	d := c.Products["app"].Environments["test"].Retry
	waits := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}
	if !d.Enabled || d.Timeout != 12*time.Hour || !slices.Equal(d.Intervals, waits) ||
		d.NotifyAfter != 5*time.Minute || d.RemindEvery != time.Hour {
		t.Fatalf("defaults: %+v", d)
	}
	c, err = parse([]byte(base+`      prod: {retry: {enabled: true, intervals: [3s]}}
retry: {enabled: false, timeout: 1h, intervals: [1s, 2s], notify_after: 2m, remind_every: 10m}
`), ".")
	if err != nil {
		t.Fatal(err)
	}
	envs := c.Products["app"].Environments
	p := envs["prod"].Retry
	if envs["test"].Retry.Enabled || len(envs["test"].Retry.Intervals) != 2 || !p.Enabled || p.Timeout != time.Hour ||
		p.NotifyAfter != 2*time.Minute || p.RemindEvery != 10*time.Minute || !slices.Equal(p.Intervals, []time.Duration{3 * time.Second}) {
		t.Fatal(envs)
	}
	for _, bad := range []string{"timeout: 0s", "notify_after: -2m", "remind_every: 0s", "intervals: []", "intervals: [1s, 0s]", "intervals: [oops]", "unknown: true"} {
		for _, prefix := range []string{"", "      prod:\n        "} {
			if _, err := parse([]byte(base+prefix+"retry: {"+bad+"}\n"), "."); err == nil {
				t.Errorf("accepted %s", bad)
			}
		}
	}
}
