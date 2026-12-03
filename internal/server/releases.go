package server

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/release"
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

// pushRelease takes a release document. A usable one is stored (201, or
// 200 when the same content is already stored); an unusable one is stored
// as rejected with the reason, once per document, and answered 422 with
// its number.
func (s *Server) pushRelease(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	doc, err := c.body()
	if err != nil {
		return nil, err
	}
	rel, unusable := release.Parse(doc)
	if unusable == nil && rel.Product != product {
		unusable = fmt.Errorf("the release is of product %s, not of %s", rel.Product, product)
	}
	if unusable != nil {
		row, added, err := s.st.AddRejectedRelease(product, unusable.Error(), doc)
		if err != nil {
			return nil, err
		}
		c.detail = fmt.Sprintf("release %d rejected: %s", row.Number, row.Reason)
		if !added {
			c.detail = fmt.Sprintf("release %d already stored as rejected: %s", row.Number, row.Reason)
		}
		return nil, &httpError{status: http.StatusUnprocessableEntity, message: row.Reason, number: row.Number}
	}
	row, added, err := s.st.AddRelease(rel, doc)
	if err != nil {
		return nil, err
	}
	if added {
		c.status = http.StatusCreated
		c.detail = fmt.Sprintf("release %d added, revision %s", row.Number, row.Revision)
	} else {
		c.detail = fmt.Sprintf("release %d already stored with the same content", row.Number)
	}
	return api.PushResult{Number: row.Number, Added: added}, nil
}

// listReleases lists the releases of a product, newest first; ?limit=N
// keeps the N newest (0 or absent: all).
func (s *Server) listReleases(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	limit := 0
	if v := c.r.URL.Query().Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 0 {
			return nil, errorf(http.StatusBadRequest, "limit %q: must be a number, 0 or more", v)
		}
	}
	rows, err := s.st.Releases(product, limit)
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
