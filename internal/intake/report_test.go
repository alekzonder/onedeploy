package intake

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// specReport is the example of the design, byte for byte.
const specReport = `{
  "format": 1,
  "revision": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
  "subject": "fix login redirect",
  "complete": true,
  "builds": [
    { "build": "api", "status": "built", "version": "15", "modified": false },
    { "build": "web", "status": "failed", "stage": "test", "error": "exit code 1" },
    { "build": "deploy-config", "status": "skipped" }
  ]
}`

// builderReport is a report as the builder sends it, with keys the master
// does not read.
const builderReport = `{"format":1,"config":"myapp","revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","subject":"fix login redirect","source":"repository","complete":true,"builds":[{"build":"api","module":"docker","status":"built","version":"15","revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","ref":"registry.example.com/myapp/api:15","modified":false,"took_ms":1200},{"build":"web","module":"docker","status":"failed","stage":"test","error":"exit code 1","attempt":1,"attempts":3},{"build":"docs","module":"docker","status":"skipped","reason":"no changes in watched paths"}]}`

func mustParseReport(t *testing.T, data string) *Report {
	t.Helper()
	r, err := ParseReport([]byte(data))
	if err != nil {
		t.Fatalf("ParseReport(%s): %v", data, err)
	}
	return r
}

func TestParseReport(t *testing.T) {
	r := mustParseReport(t, specReport)
	sum := sha256.Sum256([]byte(specReport))
	want := &Report{Digest: hex.EncodeToString(sum[:]), Revision: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
		Subject: "fix login redirect", Complete: true,
		Builds: []ReportBuild{{"api", "built"}, {"deploy-config", "skipped"}, {"web", "failed"}}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("got %+v\nwant %+v", r, want)
	}
	if r.Clean() {
		t.Error("a report with a failed build is clean")
	}
}

func TestParseReportIgnoresUnknownKeys(t *testing.T) {
	r := mustParseReport(t, builderReport)
	want := []ReportBuild{{"api", "built"}, {"docs", "skipped"}, {"web", "failed"}}
	if r.Revision != "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678" || r.Subject != "fix login redirect" || !r.Complete ||
		r.BuildsError != "" || !reflect.DeepEqual(r.Builds, want) || r.Clean() {
		t.Fatalf("%+v", r)
	}
}

func TestDone(t *testing.T) {
	for status, want := range map[string]bool{
		"built": true, "skipped": true,
		"failed": false, "gave_up": false, "blocked": false, "": false, "published": false, "Built": false,
	} {
		if got := Done(status); got != want {
			t.Errorf("Done(%q) = %v", status, got)
		}
	}
}

func TestParseReportBuildsError(t *testing.T) {
	cases := []struct {
		value, text string // text: the BuildsError wanted; "" clean
	}{
		{`"the config has no builds section"`, "the config has no builds section"},
		{`true`, "the builds could not be read"},
		{`{"error":"x"}`, "the builds could not be read"},
		{`0`, "the builds could not be read"},
		{`null`, ""},
		{`false`, ""},
		{`""`, ""},
	}
	for _, c := range cases {
		r := mustParseReport(t, `{"format":1,"revision":"abc","builds_error":`+c.value+`,"builds":[]}`)
		if r.BuildsError != c.text || r.Clean() != (c.text == "") {
			t.Errorf("builds_error %s: %q, clean %v", c.value, r.BuildsError, r.Clean())
		}
	}
}

func TestParseReportRefuses(t *testing.T) {
	many := make([]string, 501)
	for i := range many {
		many[i] = fmt.Sprintf(`{"build":"b%d","status":"built"}`, i)
	}
	cases := []struct{ data, want string }{
		{`nonsense`, "the report is not JSON: "},
		{``, "the report is not JSON: "},
		{`[]`, "the report is not a JSON object"},
		{`"x"`, "the report is not a JSON object"},
		{`{"format":2}`, "unsupported report format 2"},
		{`{"format":"1"}`, `unsupported report format "1"`},
		{`{}`, "the report has no format"},
		{`{"format":null}`, "the report has no format"},
		{`{"format":1} {}`, "the report is not JSON: "},
		{`{"format":1,"builds":[{"status":"built"}]}`, "build 1: the name is missing"},
		{`{"format":1,"builds":[{"build":"a","status":"built"},{"build":"b"},{"build":""}]}`, "build 3: the name is missing"},
		{`{"format":1,"builds":[{"build":"a\nb","status":"built"}]}`, "build 1: the name has a control or format character"},
		{`{"format":1,"builds":[{"build":"we\u200bb","status":"built"}]}`, "build 1: the name has a control or format character"},
		{`{"format":1,"builds":[{"build":"web","status":"` + strings.Repeat("f", 41) + `"}]}`, "build 1: the status is longer than 40 bytes"},
		{`{"format":1,"builds":[{"build":"web","status":"fail\ned"}]}`, "build 1: the status may hold only printable characters other than spaces"},
		{`{"format":1,"builds":[{"build":"web","status":"\u202ebuilt"}]}`, "build 1: the status may hold only printable characters other than spaces"},
		{`{"format":1,"builds":[{"build":"web","status":"gave up"}]}`, "build 1: the status may hold only printable characters other than spaces"},
		{`{"format":1,"revision":"\u001b[31ma1b2c3d"}`, "the revision has a control or format character"},
		{`{"format":1,"revision":"a1b2\u200bc3d"}`, "the revision has a control or format character"},
		{`{"format":1,"revision":"a1b2\u2028c3d"}`, "the revision has a control or format character"},
		{`{"format":1,"builds":[{"build":"we\u2029b","status":"built"}]}`, "build 1: the name has a control or format character"},
		{`{"format":1,"builds":[{"build":"` + strings.Repeat("a", 201) + `"}]}`, "build 1: the name is longer than 200 bytes"},
		{`{"format":1,"builds":[` + strings.Join(many, ",") + `]}`, "the report has 501 builds, at most 500"},
		{`{"format":1,"builds":[{"build":"a","status":1}]}`, "the report: builds.status: a number where a string is expected"},
		{`{"format":1,"builds":"api"}`, "the report: builds: a string where an array is expected"},
		{`{"format":1,"complete":"yes"}`, "the report: complete: a string where a boolean is expected"},
		{`{"format":1,"revision":"` + strings.Repeat("a", 201) + `"}`, "the revision is longer than 200 bytes"},
	}
	for _, c := range cases {
		r, err := ParseReport([]byte(c.data))
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%.80s: %+v, %v; want %q", c.data, r, err, c.want)
		}
	}
	// 500 builds are allowed.
	if _, err := ParseReport([]byte(`{"format":1,"builds":[` + strings.Join(many[:500], ",") + `]}`)); err != nil {
		t.Errorf("500 builds: %v", err)
	}
	// A short status the master does not know is accepted, and not done.
	r, err := ParseReport([]byte(`{"format":1,"builds":[{"build":"web","status":"` + strings.Repeat("q", 40) + `"},{"build":"api","status":"queued"}]}`))
	if err != nil || len(r.Builds) != 2 || r.Builds[0].Status != "queued" || Done(r.Builds[0].Status) || r.Clean() {
		t.Errorf("unknown statuses: %+v, %v", r, err)
	}
	// A name of 200 bytes is allowed.
	if _, err := ParseReport([]byte(`{"format":1,"builds":[{"build":"` + strings.Repeat("a", 200) + `"}]}`)); err != nil {
		t.Errorf("a name of 200 bytes: %v", err)
	}
}

func TestParseReportLastEntryWins(t *testing.T) {
	r := mustParseReport(t, `{"format":1,"builds":[{"build":"web","status":"failed"},{"build":"api","status":"built"},{"build":"web","status":"built"}]}`)
	if want := []ReportBuild{{"api", "built"}, {"web", "built"}}; !reflect.DeepEqual(r.Builds, want) || !r.Clean() {
		t.Fatalf("%+v", r)
	}
	r = mustParseReport(t, `{"format":1,"builds":[{"build":"web","status":"built"},{"build":"web"}]}`)
	if want := []ReportBuild{{"web", ""}}; !reflect.DeepEqual(r.Builds, want) || r.Clean() {
		t.Fatalf("a build without a status last: %+v", r)
	}
}

func TestEmptyReportIsClean(t *testing.T) {
	for _, data := range []string{`{"format":1}`, `{"format":1,"builds":[]}`, `{"format":1,"builds":null,"builds_error":null}`} {
		r := mustParseReport(t, data)
		if !r.Clean() || len(r.Builds) != 0 || r.Complete || r.Revision != "" {
			t.Errorf("%s: %+v", data, r)
		}
	}
}

func TestParseReportCleansTheSubject(t *testing.T) {
	r := mustParseReport(t, `{"format":1,"subject":"fix\tlogin\nredirect\u0007"}`)
	if r.Subject != "fix login redirect " {
		t.Errorf("subject %q", r.Subject)
	}
	r = mustParseReport(t, `{"format":1,"subject":"fix\u202elogin\u200b","builds_error":"no\u202ebuilds"}`)
	if r.Subject != "fix login " || r.BuildsError != "no builds" {
		t.Errorf("format characters: subject %q, builds_error %q", r.Subject, r.BuildsError)
	}
	r = mustParseReport(t, `{"format":1,"subject":"fix\u2028login\u2029redirect","builds_error":"no\u2028builds"}`)
	if r.Subject != "fix login redirect" || r.BuildsError != "no builds" {
		t.Errorf("line separators: subject %q, builds_error %q", r.Subject, r.BuildsError)
	}
	long := strings.Repeat("ж", 301)
	r = mustParseReport(t, `{"format":1,"subject":"`+long+`"}`)
	if r.Subject != strings.Repeat("ж", 300) {
		t.Errorf("subject of %d characters", len([]rune(r.Subject)))
	}
}
