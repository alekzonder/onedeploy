package server

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
)

const reportPath = "/api/v1/products/crafter/builds/report"

// builderReport is a report as the builder sends it: api built, web
// failed, docs skipped, and keys the master does not read.
const builderReport = `{"format":1,"config":"myapp","revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","subject":"fix login redirect","source":"repository","complete":true,"builds":[{"build":"api","module":"docker","status":"built","version":"15","revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","ref":"registry.example.com/myapp/api:15","modified":false,"took_ms":1200},{"build":"web","module":"docker","status":"failed","stage":"test","error":"exit code 1","attempt":1,"attempts":3},{"build":"docs","module":"docker","status":"skipped","reason":"no changes in watched paths"}]}`

const reportCommit = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

// report sends a report of crafter and expects 202.
func (e *env) report(token, body string) api.BuildReportResult {
	e.t.Helper()
	code, data := e.do("POST", reportPath, token, []byte(body))
	if code != 202 {
		e.t.Fatalf("report: %d %s", code, data)
	}
	var res api.BuildReportResult
	decode(e.t, data, &res)
	return res
}

// outcomes is "<build> <status> <done> <revision>" of every outcome of
// crafter.
func (e *env) outcomes() []string {
	e.t.Helper()
	list, err := e.st.BuildOutcomes("crafter")
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, o := range list {
		out = append(out, strings.Join([]string{o.Build, o.Status, map[bool]string{true: "done", false: "not-done"}[o.Done], o.Revision[:7]}, " "))
		if o.Reported.IsZero() || o.Reported.Nanosecond() != 0 {
			e.t.Errorf("reported %v", o.Reported)
		}
	}
	return out
}

func TestBuildReport(t *testing.T) {
	e := newEnv(t)
	before := time.Now()
	res := e.report(e.publisher, builderReport)
	after := time.Now()
	if res.Clean || !reflect.DeepEqual(res.NotDone, []string{"web failed"}) {
		t.Fatalf("%+v", res)
	}
	if got, want := e.outcomes(), []string{"api built done a1b2c3d", "docs skipped done a1b2c3d", "web failed not-done a1b2c3d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outcomes %q", got)
	}
	rep, err := e.st.LastBuildReport("crafter")
	if err != nil || rep == nil || rep.Revision != reportCommit || rep.Subject != "fix login redirect" || rep.Clean || !rep.Complete ||
		rep.Used || rep.Received.Before(before) || rep.Received.After(after) {
		t.Fatalf("report %+v %v", rep, err)
	}

	// A partial report updates the builds it names.
	res = e.report(e.publisher, `{"format":1,"revision":"b2c3d4e000000000000000000000000000000000","complete":false,"builds":[{"build":"web","status":"built"}]}`)
	if !res.Clean || res.NotDone == nil || len(res.NotDone) != 0 {
		t.Fatalf("partial: %+v", res)
	}
	if got, want := e.outcomes(), []string{"api built done a1b2c3d", "docs skipped done a1b2c3d", "web built done b2c3d4e"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after a partial report: %q", got)
	}
	// A complete report replaces them.
	res = e.report(e.user, `{"format":1,"revision":"c3d4e5f000000000000000000000000000000000","complete":true,"builds":[{"build":"api","status":"gave_up"}]}`)
	if res.Clean || !reflect.DeepEqual(res.NotDone, []string{"api gave_up"}) {
		t.Fatalf("complete: %+v", res)
	}
	if got, want := e.outcomes(), []string{"api gave_up not-done c3d4e5f"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after a complete report: %q", got)
	}
}

// TestBuildReportBuildsError: a report whose builds could not be read is
// not clean, and says so; a product without a registry section takes
// reports too.
func TestBuildReportBuildsError(t *testing.T) {
	e := newEnv(t)
	res := e.report(e.publisher, `{"format":1,"revision":"d4e5f60000000000000000000000000000000000","complete":true,"builds_error":"no builds section","builds":[]}`)
	if res.Clean || !reflect.DeepEqual(res.NotDone, []string{"the builds could not be read: no builds section"}) {
		t.Fatalf("builds_error: %+v", res)
	}
	code, body := e.do("POST", "/api/v1/products/flat683/builds/report", e.user, []byte(`{"format":1,"builds":[{"build":"x","status":"built"}]}`))
	if code != 202 {
		t.Fatalf("flat683: %d %s", code, body)
	}
	if list, _ := e.st.BuildOutcomes("flat683"); len(list) != 1 || list[0].Build != "x" || !list[0].Done {
		t.Fatalf("flat683 outcomes %+v", list)
	}
}

// TestBuildReportMakesTheMasterLook: with an interval of an hour, a new
// report makes the watcher look at the registry (after its first look,
// within the 2 s floor of pings).
func TestBuildReportMakesTheMasterLook(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	e.s.startBackground()
	var first time.Time
	waitFor(t, "the first look", func() bool {
		l, _ := e.s.watcher.Remembered("crafter")
		first = l.At
		return l.Set != nil
	})
	before := len(e.reg.Requests())
	e.report(e.publisher, builderReport)
	waitFor(t, "a look after the report", func() bool {
		l, _ := e.s.watcher.Remembered("crafter")
		return l.At.After(first)
	})
	if len(e.reg.Requests()) <= before {
		t.Error("the registry was not asked")
	}
}

// TestSameReportTwiceChangesNothing: the same bytes again leave a used
// report used and ask the registry nothing.
func TestSameReportTwiceChangesNothing(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	e.report(e.publisher, builderReport) // pings the watcher before it runs: its first look is now
	e.s.startBackground()
	waitFor(t, "the look of the report", func() bool {
		l, _ := e.s.watcher.Remembered("crafter")
		return l.Set != nil
	})
	rep, err := e.st.LastBuildReport("crafter")
	if err != nil || rep == nil {
		t.Fatal(rep, err)
	}
	if err := e.st.UseBuildReport("crafter", rep.Digest); err != nil {
		t.Fatal(err)
	}
	before := len(e.reg.Requests())
	if res := e.report(e.publisher, builderReport); res.Clean || !reflect.DeepEqual(res.NotDone, []string{"web failed"}) {
		t.Errorf("the same report: %+v", res)
	}
	if again, err := e.st.LastBuildReport("crafter"); err != nil || !again.Used || again.Digest != rep.Digest || !again.Received.Equal(rep.Received) {
		t.Errorf("after the same report: %+v %v", again, err)
	}
	time.Sleep(2500 * time.Millisecond) // past the floor of pings
	if k := len(e.reg.Requests()) - before; k != 0 {
		t.Errorf("%d requests to the registry after the same report", k)
	}
}

func TestBuildReportErrors(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		body, want string
	}{
		{`{"format":2,"builds":[]}`, "unsupported report format 2"},
		{`[]`, "the report is not a JSON object"},
		{`{"format":1,"builds":[{"build":"a","status":"built"},{"build":"b"},{"status":"built"}]}`, "build 3: the name is missing"},
	}
	for _, c := range cases {
		code, body := e.do("POST", reportPath, e.publisher, []byte(c.body))
		if got := errorOf(t, body); code != 400 || got.Error != c.want {
			t.Errorf("%s: %d %s", c.body, code, body)
		}
	}
	code, body := e.do("POST", "/api/v1/products/nosuch/builds/report", e.user, []byte(builderReport))
	if got := errorOf(t, body); code != 404 || got.Error != "unknown product nosuch" {
		t.Errorf("unknown product: %d %s", code, body)
	}
	if list, _ := e.st.BuildOutcomes("crafter"); len(list) != 0 {
		t.Errorf("stored: %+v", list)
	}
	if rep, _ := e.st.LastBuildReport("crafter"); rep != nil {
		t.Errorf("stored: %+v", rep)
	}
}

// partialReport is a report that is not complete, naming the builds
// <prefix>0 .. <prefix>n-1 built.
func partialReport(prefix string, n int) string {
	builds := make([]string, n)
	for i := range builds {
		builds[i] = fmt.Sprintf(`{"build":"%s%d","status":"built"}`, prefix, i)
	}
	return `{"format":1,"complete":false,"builds":[` + strings.Join(builds, ",") + `]}`
}

// TestBuildOutcomesAreBounded: a product keeps at most 2000 build
// outcomes; a report that would keep more is refused with 422 and stores
// nothing; a complete report replaces them.
func TestBuildOutcomesAreBounded(t *testing.T) {
	e := newEnv(t)
	for _, prefix := range []string{"a", "b", "c", "d"} {
		e.report(e.publisher, partialReport(prefix, 500))
	}
	if list, _ := e.st.BuildOutcomes("crafter"); len(list) != 2000 {
		t.Fatalf("%d outcomes, want 2000", len(list))
	}
	// Builds already kept do not count twice.
	e.report(e.publisher, partialReport("a", 3))
	before, _ := e.st.LastBuildReport("crafter")
	code, body := e.do("POST", reportPath, e.publisher, []byte(partialReport("e", 2)))
	want := "the report would make crafter keep 2002 build outcomes, at most 2000: a complete report replaces them"
	if got := errorOf(t, body); code != 422 || got.Error != want {
		t.Fatalf("over the bound: %d %s", code, body)
	}
	if list, _ := e.st.BuildOutcomes("crafter"); len(list) != 2000 {
		t.Errorf("%d outcomes after a refused report", len(list))
	}
	if rep, _ := e.st.LastBuildReport("crafter"); rep == nil || rep.Digest != before.Digest {
		t.Errorf("the refused report was stored: %+v", rep)
	}
	e.report(e.publisher, `{"format":1,"complete":true,"builds":[{"build":"e0","status":"built"}]}`)
	if list, _ := e.st.BuildOutcomes("crafter"); len(list) != 1 {
		t.Errorf("%d outcomes after a complete report", len(list))
	}
}

func TestBuildReportAudited(t *testing.T) {
	e := newEnv(t)
	e.report(e.publisher, builderReport)
	e.report(e.publisher, builderReport)
	e.report(e.user, `{"format":1,"revision":"`+reportCommit+`","builds":[{"build":"web","status":"built"}]}`)
	e.report(e.user, `{"format":1,"builds":[{"build":"a","status":"failed"},{"build":"b","status":"blocked"},{"build":"c"},{"build":"d","status":"no"}]}`)
	if code, _ := e.do("POST", reportPath, e.publisher, []byte(`{"format":3}`)); code != 400 {
		t.Fatalf("bad report: %d", code)
	}
	entries, err := e.st.AuditEntries("crafter", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, en := range entries {
		got = append([]string{en.Token + " " + en.Action + " " + map[bool]string{true: "ok", false: "failed"}[en.OK] + " " + en.Detail}, got...)
	}
	want := []string{
		"crafter build.report ok report of a1b2c3d: 3 builds, not done: web failed",
		"crafter build.report ok the same report again",
		"alice build.report ok report of a1b2c3d: 1 build, clean",
		"alice build.report ok report: 4 builds, not done: a failed, b blocked, c without a status (and 1 more)",
		"crafter build.report failed unsupported report format 3",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("audit:\n%s", strings.Join(got, "\n"))
	}
}

func TestPublisherTokenReportsOnly(t *testing.T) {
	e := newSetEnv(t)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/products/crafter/releases"},
		{"POST", "/api/v1/products/crafter/releases/check"},
		{"GET", nextPath},
		{"POST", nextPath},
		{"GET", "/api/v1/products/crafter/releases"},
	} {
		code, body := e.do(c.method, c.path, e.publisher, nil)
		if want := "a publisher token may not call " + c.method + " " + c.path; code != 403 || errorOf(t, body).Error != want {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	code, body := e.do("POST", "/api/v1/products/flat683/builds/report", e.publisher, []byte(builderReport))
	if got := errorOf(t, body); code != 403 || got.Error != "the publisher token of crafter may report the builds of crafter only, not of flat683" {
		t.Errorf("another product: %d %s", code, body)
	}
	if code, body = e.do("POST", reportPath, e.agent, []byte(builderReport)); code != 403 {
		t.Errorf("agent: %d %s", code, body)
	}
	e.report(e.publisher, builderReport)
	if list, _ := e.st.BuildOutcomes("flat683"); len(list) != 0 {
		t.Errorf("flat683 outcomes %+v", list)
	}
	if k := len(e.reg.Requests()); k != 0 {
		t.Errorf("%d requests to the registry", k)
	}
	if releases, _ := e.st.Releases("crafter", 0); len(releases) != 0 {
		t.Errorf("releases %+v", releases)
	}
}

func TestNextSaysWhichBuildIsNotDone(t *testing.T) {
	e := newSetEnv(t)
	e.description("4")
	e.image("crafter/api", "15")
	e.image("crafter/web", "32")
	e.report(e.publisher, builderReport)
	n := e.next("")
	if n.State != "ready" || n.Held != "build" ||
		!regexp.MustCompile(`^waiting: web failed at a1b2c3d \(reported \d\d:\d\d UTC\)$`).MatchString(n.Line) {
		t.Errorf("next %+v", n)
	}
}
