package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/store"
)

// product returns the product of the route; one the configuration does not
// know is 404.
func (s *Server) product(c *call) (string, error) {
	p := c.r.PathValue("product")
	if _, ok := s.cfg.Products[p]; !ok {
		return "", errorf(http.StatusNotFound, "unknown product %s", p)
	}
	return p, nil
}

// pushRelease takes a release document (intake.Accept). A usable one is
// stored (201, or 200 when the same content is already stored); an
// unusable one is stored as rejected with the reason, once per document,
// and answered 422 with its number.
func (s *Server) pushRelease(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	doc, err := c.body()
	if err != nil {
		return nil, err
	}
	row, added, err := intake.Accept(s.st, s.cfg, product, doc)
	if err != nil {
		return nil, err
	}
	c.detail = intake.Detail(row, added)
	if row.Status == store.ReleaseRejected {
		if added {
			s.releaseRejected(product, row)
		}
		return nil, &httpError{status: http.StatusUnprocessableEntity, message: row.Reason, number: row.Number}
	}
	if added {
		c.status = http.StatusCreated
		s.releaseAccepted(product, row.Number)
	}
	return api.PushResult{Number: row.Number, Added: added}, nil
}

// releaseAccepted acts on a release newly accepted, pushed or taken from
// the registry: automation reconciles the environments of the product.
func (s *Server) releaseAccepted(product string, _ int) { s.triggerProduct(product) }

// releaseRejected acts on a rejected release newly stored, pushed or taken
// from the registry: it is logged at warn.
func (s *Server) releaseRejected(product string, row store.ReleaseRow) {
	s.log.Warn("release rejected", "product", product, "number", row.Number, "reason", row.Reason)
}

// checkReleases is the ping: the master looks at the release image of the
// product now (in the background) instead of at the next interval. The
// body is empty or {}.
func (s *Server) checkReleases(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	data, err := c.body()
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		var empty struct{}
		if err := dec.Decode(&empty); err != nil {
			return nil, errorf(http.StatusBadRequest, "request body: %v; send no body or {}", err)
		}
		if dec.More() {
			return nil, errorf(http.StatusBadRequest, "request body: more than one JSON document")
		}
	}
	ref := s.cfg.Products[product].Release.Ref
	if ref == "" {
		return nil, errorf(http.StatusConflict, `product %s has no release.ref: releases are taken only by "onedeploy release push"`, product)
	}
	s.watcher.Check(product)
	c.status = http.StatusAccepted
	c.detail = "check " + ref + " now"
	return api.CheckResult{Checking: true, Ref: ref}, nil
}

// listReleases lists the releases of a product, newest first; ?limit=N
// keeps the N newest, 1 to 1000, default 50.
func (s *Server) listReleases(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	n, err := limit(c)
	if err != nil {
		return nil, err
	}
	rows, err := s.st.Releases(product, n)
	if err != nil {
		return nil, err
	}
	out := make([]api.Release, 0, len(rows))
	for _, row := range rows {
		out = append(out, releaseOf(row, false))
	}
	return out, nil
}

// getRelease returns one release with its document; the number may be
// "latest", the newest accepted release.
func (s *Server) getRelease(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	var row *store.ReleaseRow
	v := c.r.PathValue("number")
	if v == "latest" {
		if row, err = s.st.LatestRelease(product); err != nil {
			return nil, err
		}
		if row == nil {
			return nil, errorf(http.StatusNotFound, "product %s has no accepted release", product)
		}
		return releaseOf(*row, true), nil
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || n < 1 {
		return nil, errorf(http.StatusBadRequest, "release %q: must be a number from 1, or latest", v)
	}
	if row, err = s.st.Release(product, n); err != nil {
		return nil, err
	}
	if row == nil {
		return nil, errorf(http.StatusNotFound, "product %s has no release %d", product, n)
	}
	return releaseOf(*row, true), nil
}

func releaseOf(row store.ReleaseRow, withDocument bool) api.Release {
	r := api.Release{
		Product: row.Product, Number: row.Number, Revision: row.Revision, Digest: row.Digest,
		Subject: row.Subject, Created: row.Created, Received: row.Received, Status: row.Status, Reason: row.Reason,
	}
	if withDocument {
		r.Document = string(row.Doc)
	}
	return r
}
