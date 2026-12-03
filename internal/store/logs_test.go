package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
)

func TestLogPaging(t *testing.T) {
	s, _ := openTemp(t)
	id, _ := s.AddDeployment(newDepl("shop", "prod"))
	other, _ := s.AddDeployment(newDepl("shop", "dev"))
	_ = s.AppendLog(id, "a1", "web", []api.LogLine{{Time: t0, Text: "one"}, {Time: t0, Text: "two"}})
	_ = s.AppendLog(other, "a1", "web", []api.LogLine{{Time: t0, Text: "elsewhere"}})
	_ = s.AppendLog(id, "a2", "db", []api.LogLine{{Time: t0, Text: "three"}})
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
