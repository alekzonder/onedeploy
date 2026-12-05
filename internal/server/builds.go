package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// reportShown is how many things not done the audit detail of a report
// names.
const reportShown = 3

// buildReport takes the builder's report of a run (intake.ParseReport):
// it stores the outcomes of the builds it names and, when it changed
// something, makes the watcher look at the registry now. The body is read
// as it is: unknown keys are ignored. Versions are never taken from it.
func (s *Server) buildReport(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	data, err := c.body()
	if err != nil {
		return nil, err
	}
	r, err := intake.ParseReport(data)
	if err != nil {
		return nil, errorf(http.StatusBadRequest, "%s", err.Error())
	}
	outcomes := make([]store.BuildOutcome, 0, len(r.Builds))
	notDone := []string{}
	if r.BuildsError != "" {
		notDone = append(notDone, "the builds could not be read: "+r.BuildsError)
	}
	for _, b := range r.Builds {
		outcomes = append(outcomes, store.BuildOutcome{Build: b.Build, Status: b.Status, Done: intake.Done(b.Status)})
		if !intake.Done(b.Status) {
			notDone = append(notDone, buildText(b))
		}
	}
	rep := store.BuildReport{Digest: r.Digest, Received: s.watcher.Now().UTC(),
		Revision: r.Revision, Subject: r.Subject, Clean: r.Clean(), Complete: r.Complete, BuildsError: r.BuildsError}
	changed, err := s.st.RecordBuildReport(product, rep, outcomes)
	var tooMany *store.TooManyBuildsError
	if errors.As(err, &tooMany) {
		return nil, errorf(http.StatusUnprocessableEntity, "%s", tooMany.Error())
	}
	if err != nil {
		return nil, err
	}
	if changed {
		s.watcher.Check(product)
		c.detail = reportDetail(r, notDone)
	} else {
		c.detail = "the same report again"
	}
	c.status = http.StatusAccepted
	return api.BuildReportResult{Clean: r.Clean(), NotDone: notDone}, nil
}

// buildText is a build not done as it is shown: "web failed".
func buildText(b intake.ReportBuild) string {
	if b.Status == "" {
		return b.Build + " without a status"
	}
	return b.Build + " " + b.Status
}

// reportDetail is the audit detail of a new report: "report of a1b2c3d:
// 3 builds, not done: web failed".
func reportDetail(r *intake.Report, notDone []string) string {
	what := "report"
	if r.Revision != "" {
		what = "report of " + state.ShortCommit(r.Revision)
	}
	builds := fmt.Sprintf("%d builds", len(r.Builds))
	if len(r.Builds) == 1 {
		builds = "1 build"
	}
	if len(notDone) == 0 {
		return what + ": " + builds + ", clean"
	}
	text := strings.Join(notDone[:min(len(notDone), reportShown)], ", ")
	if more := len(notDone) - reportShown; more > 0 {
		text += fmt.Sprintf(" (and %d more)", more)
	}
	return what + ": " + builds + ", not done: " + text
}
