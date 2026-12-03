package server

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/state"
	"github.com/alekzonder/onedeploy/internal/store"
)

// getState answers a state document as YAML: the desired revision, a
// revision (?revision=N) or the draft a release would give (?release=N,
// without a revision).
func (s *Server) getState(c *call) (any, error) {
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	q := c.r.URL.Query()
	rev, rel := q.Get("revision"), q.Get("release")
	var (
		st     *state.State
		header http.Header
	)
	switch {
	case rev != "" && rel != "":
		return nil, errorf(http.StatusBadRequest, "give revision or release, not both")
	case rel != "":
		st, header, err = s.releaseDraft(pair, rel)
	default:
		st, err = s.revisionState(pair, rev)
	}
	if err != nil {
		return nil, err
	}
	doc, err := st.YAML()
	if err != nil {
		return nil, err
	}
	return rawAnswer{contentType: "application/yaml", body: doc, header: header}, nil
}

// revisionState is the state of a revision; "" is the desired one.
func (s *Server) revisionState(pair api.Pair, v string) (*state.State, error) {
	if v == "" {
		row, err := s.st.Desired(pair.Product, pair.Environment)
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, errorf(http.StatusNotFound, "nothing has been applied yet")
		}
		return row.State, nil
	}
	n, err := positive("revision", v)
	if err != nil {
		return nil, err
	}
	row, err := s.st.Revision(pair.Product, pair.Environment, n)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, errorf(http.StatusNotFound, "revision %d of %s does not exist", n, pairText(pair))
	}
	return row.State, nil
}

// releaseDraft is the state a release gives the environment, with its
// pins. The header says which pins the state took (api.PinnedHeader) and
// the release's own versions of those services
// (api.ReleaseVersionsHeader); nil when it took none.
func (s *Server) releaseDraft(pair api.Pair, v string) (*state.State, http.Header, error) {
	n, err := positive("release", v)
	if err != nil {
		return nil, nil, err
	}
	row, err := s.st.Release(pair.Product, n)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case row == nil:
		return nil, nil, errorf(http.StatusNotFound, "release %d of %s does not exist", n, pair.Product)
	case row.Status == store.ReleaseRejected:
		return nil, nil, errorf(http.StatusUnprocessableEntity, "release %d of %s was rejected: %s", n, pair.Product, row.Reason)
	}
	rel, err := release.Parse(row.Doc)
	if err != nil {
		return nil, nil, fmt.Errorf("release %d of %s: %w", n, pair.Product, err)
	}
	pins, err := s.st.Pins(pair.Product, pair.Environment)
	if err != nil {
		return nil, nil, err
	}
	own, err := state.Derive(rel, n, pair.Environment, nil)
	if err != nil {
		return nil, nil, errorf(http.StatusUnprocessableEntity, "release %d of %s: %v", n, pair.Product, err)
	}
	st, err := state.Derive(rel, n, pair.Environment, pins)
	if err != nil {
		return nil, nil, errorf(http.StatusUnprocessableEntity, "release %d of %s: %v", n, pair.Product, err)
	}
	pinned, versions := url.Values{}, url.Values{}
	for name, version := range pins {
		if svc, ok := own.Services[name]; ok {
			pinned.Set(name, version)
			versions.Set(name, svc.Artifact.Version)
		}
	}
	if len(pinned) == 0 {
		return st, nil, nil
	}
	// Encode escapes every byte that is not safe in a header value.
	return st, http.Header{api.PinnedHeader: {pinned.Encode()}, api.ReleaseVersionsHeader: {versions.Encode()}}, nil
}

// listRevisions lists the revisions of an environment, newest first, each
// with its changes from the previous one. ?service= keeps the revisions
// that changed that service, with only its lines.
func (s *Server) listRevisions(c *call) (any, error) {
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	n, err := limit(c)
	if err != nil {
		return nil, err
	}
	service := c.r.URL.Query().Get("service")
	rows, err := s.st.Revisions(pair.Product, pair.Environment, 0)
	if err != nil {
		return nil, err
	}
	out := []api.Revision{}
	for i := 0; i < len(rows) && len(out) < n; i++ {
		var before map[string]state.Service
		if i+1 < len(rows) {
			before = rows[i+1].State.Services
		}
		changes := changesOf(before, rows[i].State.Services, service)
		if service != "" && len(changes) == 0 {
			continue
		}
		r, err := s.revisionOf(rows[i], changes)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// changesOf is the Summary of every service that changed, of one service
// when service is not empty.
func changesOf(before, after map[string]state.Service, service string) []string {
	out := []string{}
	for _, ch := range state.Diff(before, after) {
		if ch.Action != state.None && (service == "" || ch.Service == service) {
			out = append(out, ch.Summary())
		}
	}
	return out
}

func (s *Server) revisionOf(row store.RevisionRow, changes []string) (api.Revision, error) {
	r := api.Revision{Number: row.Number, Created: row.Created, Source: row.Source, By: row.By,
		DeploymentID: row.DeploymentID, Changes: changes}
	if row.DeploymentID != 0 {
		d, err := s.st.Deployment(row.DeploymentID)
		if err != nil {
			return api.Revision{}, err
		}
		r.DeploymentStatus = d.Status
	}
	return r, nil
}
