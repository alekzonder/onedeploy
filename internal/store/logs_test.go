package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestLogPaging(t *testing.T) {
	s, _ := openTemp(t)
	id, _ := s.AddDeployment(newDepl("shop", "prod"))
	other, _ := s.AddDeployment(newDepl("shop", "dev"))
	_ = s.AppendLog(id, "a1", "web", "", []api.LogLine{{Time: t0, Text: "one"}, {Time: t0, Text: "two"}})
	_ = s.AppendLog(other, "a1", "web", "", []api.LogLine{{Time: t0, Text: "elsewhere"}})
	_ = s.AppendLog(id, "a2", "db", "", []api.LogLine{{Time: t0, Text: "three"}})
	all, err := s.Log(id, 0, 0)
	if err != nil || len(all) != 3 {
		t.Fatalf("%+v %v", all, err)
	}
	for i, r := range all {
		if r.Seq != i+1 {
			t.Errorf("row %d seq %d", i, r.Seq)
		}
	}
	if all[2].Agent != "a2" || all[2].Service != "db" || all[2].Text != "three" || !all[2].Time.Equal(t0) {
		t.Errorf("%+v", all[2])
	}
	page, _ := s.Log(id, 1, 1)
	if len(page) != 1 || page[0].Text != "two" {
		t.Errorf("%+v", page)
	}
	if rest, _ := s.Log(id, 3, 10); len(rest) != 0 {
		t.Errorf("%+v", rest)
	}
	if o, _ := s.Log(other, 0, 0); len(o) != 1 || o[0].Seq != 1 {
		t.Errorf("%+v", o)
	}
}

// TestAppendTaskLog: a batch carries the number of its first line within
// the task; lines the master has are ignored, a gap is accepted, and a
// task that has ended takes no line.
func TestAppendTaskLog(t *testing.T) {
	s, _ := openTemp(t)
	dep, _ := s.AddDeployment(newDepl("shop", "prod"))
	id, err := s.AddTask("a1", api.Task{Kind: "release", Service: "web", DeploymentID: dep})
	if err != nil {
		t.Fatal(err)
	}
	lines := func(texts ...string) []api.LogLine {
		var out []api.LogLine
		for _, x := range texts {
			out = append(out, api.LogLine{Time: t0, Text: x})
		}
		return out
	}
	for _, c := range []struct {
		first int
		in    []api.LogLine
		fresh []string
	}{
		{1, lines("one", "two"), []string{"one", "two"}},
		{1, lines("one", "two"), nil},                              // a retried batch
		{2, lines("two", "three"), []string{"three"}},              // overlaps
		{6, lines("six"), []string{"six"}},                         // lines 4 and 5 were dropped by the agent
		{0, lines("unnumbered"), []string{"unnumbered"}},           // no number: taken as the next lines
		{7, lines("unnumbered again", "eight"), []string{"eight"}}, // 7 was taken
	} {
		got, err := s.AppendTaskLog(id, c.first, c.in)
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, l := range got {
			texts = append(texts, l.Text)
		}
		if strings.Join(texts, "|") != strings.Join(c.fresh, "|") {
			t.Errorf("first %d: fresh %q, want %q", c.first, texts, c.fresh)
		}
	}
	rows, _ := s.Log(dep, 0, 0)
	var stored []string
	for _, r := range rows {
		stored = append(stored, r.Agent+"/"+r.Service+" "+r.Text)
	}
	if strings.Join(stored, "|") != "a1/web one|a1/web two|a1/web three|a1/web six|a1/web unnumbered|a1/web eight" {
		t.Errorf("stored %q", stored)
	}
	if _, err := s.FinishTask(id, api.TaskResult{OK: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendTaskLog(id, 9, lines("late")); !errors.Is(err, ErrTaskEnded) {
		t.Errorf("ended task: %v", err)
	}
	if _, err := s.AppendTaskLog(id+100, 1, lines("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown task: %v", err)
	}
}

// TestLogRetention: the log lines of the deployments that finished before
// the cutoff are deleted, in batches; the lines of a deployment that
// finished later or still runs stay. Tasks that ended before the cutoff
// are deleted when they belong to no deployment or to one that finished
// before it; a task that has not ended, or belongs to a deployment that
// runs or finished later, stays whatever its age. Plans, deployments with
// their steps and revisions stay.
func TestLogRetention(t *testing.T) {
	s, _ := openTemp(t)
	retentionBatch = 3
	t.Cleanup(func() { retentionBatch = defaultRetentionBatch })
	cutoff := t0.Add(24 * time.Hour)
	finish := func(id int64, at time.Time) {
		t.Helper()
		d, err := s.Deployment(id)
		if err != nil {
			t.Fatal(err)
		}
		d.Status, d.Finished = "applied", &at
		if err := s.FinishDeployment(d, "applied"); err != nil {
			t.Fatal(err)
		}
	}
	lines := func(n int) []api.LogLine {
		var out []api.LogLine
		for i := range n {
			out = append(out, api.LogLine{Time: t0, Text: fmt.Sprintf("line %d", i)})
		}
		return out
	}
	old, _ := s.AddDeployment(newDepl("shop", "prod"))
	finish(old, t0)
	recent, _ := s.AddDeployment(newDepl("shop", "prod"))
	finish(recent, cutoff.Add(time.Second))
	running, _ := s.AddDeployment(newDepl("shop", "prod"))
	for _, id := range []int64{old, recent, running} {
		if err := s.AppendLog(id, "a1", "web", "", lines(7)); err != nil {
			t.Fatal(err)
		}
	}
	task := func(dep int64, end bool, at time.Time) int64 {
		t.Helper()
		s.now = func() time.Time { return at }
		id, err := s.AddTask("a1", api.Task{Kind: "check", Service: "web", DeploymentID: dep})
		if err != nil {
			t.Fatal(err)
		}
		if end {
			if _, err := s.FinishTask(id, api.TaskResult{OK: true}); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	gone := []int64{task(0, true, t0), task(0, true, t0), task(old, true, t0), task(0, true, t0), task(0, true, t0)}
	kept := []int64{
		task(0, false, t0),                     // never ended
		task(running, true, t0),                // its deployment runs
		task(running, false, t0),               // neither
		task(recent, true, t0),                 // its deployment finished after the cutoff
		task(0, true, cutoff.Add(time.Second)), // ended after the cutoff
	}
	logs, err := s.DeleteLogsBefore(cutoff)
	if err != nil || logs != 7 {
		t.Fatalf("logs %d %v", logs, err)
	}
	tasks, err := s.DeleteTasksBefore(cutoff)
	if err != nil || tasks != int64(len(gone)) {
		t.Fatalf("tasks %d %v", tasks, err)
	}
	if rows, _ := s.Log(old, 0, 0); len(rows) != 0 {
		t.Errorf("old: %d lines", len(rows))
	}
	for _, id := range []int64{recent, running} {
		if rows, _ := s.Log(id, 0, 0); len(rows) != 7 {
			t.Errorf("deployment %d: %d lines", id, len(rows))
		}
	}
	for _, id := range gone {
		if _, err := s.Task(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("task %d: %v", id, err)
		}
	}
	for _, id := range kept {
		if _, err := s.Task(id); err != nil {
			t.Errorf("task %d: %v", id, err)
		}
	}
	if d, err := s.Deployment(old); err != nil || len(d.Steps) != 1 {
		t.Errorf("the deployment or its steps went: %+v %v", d, err)
	}
	if n, _ := s.DeleteLogsBefore(cutoff); n != 0 {
		t.Errorf("again: %d", n)
	}
}

// TestLogTail: the last lines of one agent and service of a deployment,
// oldest first.
func TestLogTail(t *testing.T) {
	s, _ := openTemp(t)
	id, _ := s.AddDeployment(newDepl("shop", "prod"))
	_ = s.AppendLog(id, "a1", "web", "", []api.LogLine{{Time: t0, Text: "w1"}, {Time: t0, Text: "w2"}, {Time: t0, Text: "w3"}})
	_ = s.AppendLog(id, "a2", "web", "", []api.LogLine{{Time: t0, Text: "other agent"}})
	_ = s.AppendLog(id, "a1", "db", "", []api.LogLine{{Time: t0, Text: "other service"}})
	_ = s.AppendLog(id, "a1", "web", "", []api.LogLine{{Time: t0, Text: "w4"}})
	rows, err := s.LogTail(id, "a1", "web", "", 3)
	var got []string
	for _, r := range rows {
		got = append(got, r.Text)
	}
	if err != nil || strings.Join(got, ",") != "w2,w3,w4" {
		t.Errorf("%q %v", got, err)
	}
}

// TestLogRetentionBoundary: a deployment or a task that ended exactly at
// the cutoff is kept; one a second earlier is deleted.
func TestLogRetentionBoundary(t *testing.T) {
	s, _ := openTemp(t)
	cutoff := t0.Add(24 * time.Hour)
	add := func(at time.Time) (int64, int64) {
		t.Helper()
		id, err := s.AddDeployment(newDepl("shop", "prod"))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AppendLog(id, "a1", "web", "", []api.LogLine{{Time: t0, Text: "x"}}); err != nil {
			t.Fatal(err)
		}
		d, _ := s.Deployment(id)
		d.Status, d.Finished = "applied", &at
		if err := s.FinishDeployment(d, "applied"); err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return at }
		task, err := s.AddTask("a1", api.Task{Kind: "check", Service: "web"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishTask(task, api.TaskResult{OK: true}); err != nil {
			t.Fatal(err)
		}
		return id, task
	}
	atDep, atTask := add(cutoff)
	beforeDep, beforeTask := add(cutoff.Add(-time.Second))
	if n, err := s.DeleteLogsBefore(cutoff); n != 1 || err != nil {
		t.Fatalf("logs %d %v", n, err)
	}
	if n, err := s.DeleteTasksBefore(cutoff); n != 1 || err != nil {
		t.Fatalf("tasks %d %v", n, err)
	}
	if rows, _ := s.Log(atDep, 0, 0); len(rows) != 1 {
		t.Errorf("at the cutoff: the log went")
	}
	if rows, _ := s.Log(beforeDep, 0, 0); len(rows) != 0 {
		t.Errorf("before the cutoff: the log stayed")
	}
	if _, err := s.Task(atTask); err != nil {
		t.Errorf("at the cutoff: %v", err)
	}
	if _, err := s.Task(beforeTask); !errors.Is(err, ErrNotFound) {
		t.Errorf("before the cutoff: %v", err)
	}
}

func TestLogTailOfASlot(t *testing.T) {
	s, _ := openTemp(t)
	id, _ := s.AddDeployment(newDepl("shop", "prod"))
	_ = s.AppendLog(id, "a", "web", "7", []api.LogLine{{Time: t0, Text: "seven"}})
	_ = s.AppendLog(id, "a", "web", "8", []api.LogLine{{Time: t0, Text: "eight"}})
	_ = s.AppendLog(id, "a", "web", "", []api.LogLine{{Time: t0, Text: "plain"}})
	rows, err := s.LogTail(id, "a", "web", "7", 10)
	if err != nil || len(rows) != 1 || rows[0].Text != "seven" || rows[0].Slot != "7" {
		t.Errorf("%+v %v", rows, err)
	}
	all, _ := s.Log(id, 0, 0)
	if len(all) != 3 || all[0].Slot != "7" || all[1].Slot != "8" || all[2].Slot != "" {
		t.Errorf("%+v", all)
	}
	task, err := s.AddTask("a", api.Task{Kind: "release", Service: "web", Slot: "7", DeploymentID: id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendTaskLog(task, 1, []api.LogLine{{Time: t0, Text: "from the task"}}); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.LogTail(id, "a", "web", "7", 10)
	if len(rows) != 2 || rows[1].Text != "from the task" || rows[1].Slot != "7" {
		t.Errorf("%+v", rows)
	}
}
