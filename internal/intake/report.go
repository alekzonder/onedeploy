package intake

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// ReportFormat is the format of the builder's report the master reads.
const ReportFormat = 1

// The limits of a report.
const (
	MaxReportBuilds = 500 // builds in one report
	MaxBuildName    = 200 // bytes of a build's name, and of the revision
	MaxBuildStatus  = 40  // bytes of a build's status
)

// maxReportSubject is how many characters of the subject are kept.
const maxReportSubject = 300

// The statuses of a build the builder reports that count as done; every
// other status, also one the master does not know, is not done.
const (
	StatusBuilt   = "built"
	StatusSkipped = "skipped"
)

// noBuildsText is the BuildsError of a report whose builds_error is not a
// string.
const noBuildsText = "the builds could not be read"

// ReportBuild is the outcome of one build in a report.
type ReportBuild struct{ Build, Status string }

// Report is what the master reads of a report of the builder: how a run
// on a commit ended, build by build. Versions are never taken from it.
type Report struct {
	Digest            string // sha256 (hex) of the bytes received
	Revision, Subject string
	Complete          bool
	BuildsError       string        // not empty: the builder could not read the list of builds
	Builds            []ReportBuild // by build, each once
}

// rawReport is the part of the report the master reads; every other key
// is ignored.
type rawReport struct {
	Format      json.RawMessage `json:"format"`
	Revision    string          `json:"revision"`
	Subject     string          `json:"subject"`
	Complete    bool            `json:"complete"`
	BuildsError json.RawMessage `json:"builds_error"`
	Builds      []struct {
		Build  string `json:"build"`
		Status string `json:"status"`
	} `json:"builds"`
}

// ParseReport reads a report of the builder. Unknown keys are ignored at
// every level; a build named twice counts by its last entry.
func ParseReport(data []byte) (*Report, error) {
	var probe any
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("the report is not JSON: %w", err)
	}
	if _, ok := probe.(map[string]any); !ok {
		return nil, errors.New("the report is not a JSON object")
	}
	var raw rawReport
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, typeError(err)
	}
	if err := checkFormat(raw.Format); err != nil {
		return nil, err
	}
	if len(raw.Revision) > MaxBuildName {
		return nil, fmt.Errorf("the revision is longer than %d bytes", MaxBuildName)
	}
	if strings.IndexFunc(raw.Revision, controlOrFormat) >= 0 {
		return nil, errors.New("the revision has a control or format character")
	}
	if len(raw.Builds) > MaxReportBuilds {
		return nil, fmt.Errorf("the report has %d builds, at most %d", len(raw.Builds), MaxReportBuilds)
	}
	sum := sha256.Sum256(data)
	r := &Report{Digest: hex.EncodeToString(sum[:]), Revision: raw.Revision, Subject: cleanText(raw.Subject),
		Complete: raw.Complete, BuildsError: buildsError(raw.BuildsError)}
	byName := map[string]string{}
	for i, b := range raw.Builds {
		if err := checkBuild(b.Build, b.Status); err != nil {
			return nil, fmt.Errorf("build %d: %w", i+1, err)
		}
		byName[b.Build] = b.Status
	}
	for name, status := range byName {
		r.Builds = append(r.Builds, ReportBuild{Build: name, Status: status})
	}
	slices.SortFunc(r.Builds, func(a, b ReportBuild) int { return strings.Compare(a.Build, b.Build) })
	return r, nil
}

// checkBuild checks the name and the status of a build of a report.
func checkBuild(name, status string) error {
	switch {
	case name == "":
		return errors.New("the name is missing")
	case len(name) > MaxBuildName:
		return fmt.Errorf("the name is longer than %d bytes", MaxBuildName)
	case strings.IndexFunc(name, controlOrFormat) >= 0:
		return errors.New("the name has a control or format character")
	case len(status) > MaxBuildStatus:
		return fmt.Errorf("the status is longer than %d bytes", MaxBuildStatus)
	case strings.IndexFunc(status, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) >= 0:
		return errors.New("the status may hold only printable characters other than spaces")
	}
	return nil
}

// controlOrFormat is true for a control character, for the line and
// paragraph separators U+2028 and U+2029 (Zl, Zp: they break a line as a
// control character does, and count as one here) and for a Unicode format
// character (Cf: U+200B, U+202E, ...), which is invisible or reorders text
// where it is read.
func controlOrFormat(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf)
}

// checkFormat accepts format 1 only.
func checkFormat(raw json.RawMessage) error {
	v := bytes.TrimSpace(raw)
	switch {
	case len(v) == 0 || string(v) == "null":
		return errors.New("the report has no format")
	case string(v) == fmt.Sprint(ReportFormat):
		return nil
	case len(v) > 40:
		v = append(v[:40:40], "…"...)
	}
	return fmt.Errorf("unsupported report format %s", v)
}

// buildsError is the BuildsError of the value of builds_error: none for
// null, false and "", the string, else noBuildsText.
func buildsError(raw json.RawMessage) string {
	v := bytes.TrimSpace(raw)
	switch string(v) {
	case "", "null", "false", `""`:
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil && s != "" {
		return cleanText(s)
	}
	return noBuildsText
}

// cleanText is a text of a report as it is kept: its control and format
// characters become spaces, and it is cut to maxReportSubject characters.
func cleanText(s string) string {
	s = strings.Map(func(r rune) rune {
		if controlOrFormat(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxReportSubject {
		s = string(r[:maxReportSubject])
	}
	return s
}

// typeError says which key of the report has a value of the wrong type.
func typeError(err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Errorf("the report: %s: a %s where %s is expected", te.Field, te.Value, kindName(te.Type.Kind().String()))
	}
	return fmt.Errorf("the report: %w", err)
}

// kindName is a Go kind as a JSON type, with its article.
func kindName(kind string) string {
	switch kind {
	case "string":
		return "a string"
	case "bool":
		return "a boolean"
	case "slice":
		return "an array"
	case "struct":
		return "an object"
	}
	return kind
}

// Done tells whether a build of this status is done: built or skipped.
// failed, gave_up, blocked and every status the master does not know are
// not done.
func Done(status string) bool { return status == StatusBuilt || status == StatusSkipped }

// Clean is true when the builds could be read and every build the report
// names is done.
func (r *Report) Clean() bool {
	if r.BuildsError != "" {
		return false
	}
	for _, b := range r.Builds {
		if !Done(b.Status) {
			return false
		}
	}
	return true
}
