package store

import (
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
