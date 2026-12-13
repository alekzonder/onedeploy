package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/intake"
	"github.com/alekzonder/onedeploy/internal/release"
	"github.com/alekzonder/onedeploy/internal/server/config"
)

// nextRelease shows the set of the product in the registry judged against
// its last release. It looks now, under the request's context, unless
// ?remembered=true: then it asks the registry nothing.
func (s *Server) nextRelease(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	remembered := false
	switch v := c.r.URL.Query().Get("remembered"); v {
	case "", "false":
	case "true":
		remembered = true
	default:
		return nil, errorf(http.StatusBadRequest, "remembered %q: must be true or false", v)
	}
	var looked intake.Look
	if !remembered {
		looked, _ = s.watcher.Look(c.r.Context(), product)
	}
	l, d, err := s.watcher.Judge(product)
	if err != nil {
		return nil, nextError(err)
	}
	if !remembered {
		l.Err = looked.Err // it may say the registry did not answer in time
	}
	last, err := s.st.LatestRelease(product)
	if err != nil {
		return nil, err
	}
	mode := s.cfg.Products[product].Release
	if mode == "" {
		mode = config.ReleaseApprove
	}
	n := api.NextRelease{Product: product, Mode: mode, State: d.State, Held: d.Held, Line: d.Line(),
		RegistryError: l.Err, Images: []api.NextImage{}}
	if wait, err := s.st.ManifestWait(product); err != nil {
		return nil, err
	} else if wait.Reason != "" {
		n.ManifestWait = fmt.Sprintf("deploy-config since %s UTC: %s", wait.Since.UTC().Format("2006-01-02 15:04:05"), wait.Reason)
	}
	var lastRel *release.Release
	if last != nil {
		n.Last = last.Number
		if lastRel, err = release.Parse(last.Doc); err != nil {
			return nil, fmt.Errorf("release %d of %s: %w", last.Number, product, err)
		}
	}
	if l.Set != nil {
		at := l.At
		n.Looked, n.Key = &at, l.Set.Key()
		n.Images, n.New = nextImages(l.Set, lastRel)
	}
	return n, nil
}

// nextImages pairs every image of the set with the same ref in the last
// release (nil: none), the description last; new is true when any of
// them is new. An image the registry gave no version (not pushed yet, not
// read) is not new.
func nextImages(set *intake.Set, last *release.Release) (images []api.NextImage, anyNew bool) {
	images = make([]api.NextImage, 0, len(set.Images)+1)
	for _, im := range set.Images {
		var was *api.ReleaseImage
		if last != nil {
			if a, ok := last.Artifacts[im.Ref]; ok {
				was = &api.ReleaseImage{Ref: im.Ref, Version: a.Version, Revision: a.Revision, Modified: a.Modified}
			}
		}
		images = append(images, nextImage(im, was, false))
	}
	var was *api.ReleaseImage
	if last != nil && last.Description != nil && last.Description.Ref == set.Description.Ref {
		d := last.Description
		was = &api.ReleaseImage{Ref: d.Ref, Version: d.Version, Revision: d.Revision, Modified: d.Modified}
	}
	images = append(images, nextImage(set.Description, was, true))
	for _, im := range images {
		anyNew = anyNew || im.New
	}
	return images, anyNew
}

func nextImage(im intake.Image, was *api.ReleaseImage, description bool) api.NextImage {
	return api.NextImage{Ref: im.Ref, Description: description, Release: was,
		Registry: &api.ReleaseImage{Ref: im.Ref, Version: im.Version, Revision: im.Revision, Modified: im.Modified},
		New:      im.Version != "" && (was == nil || was.Version != im.Version)}
}

// createRelease makes a release of the set the master remembers (it does
// not look). The body is absent, {} or a CreateRequest. The watcher tells
// automation of the release (OnRelease).
func (s *Server) createRelease(c *call) (any, error) {
	product, err := s.product(c)
	if err != nil {
		return nil, err
	}
	var req api.CreateRequest
	data, err := c.body()
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return nil, errorf(http.StatusBadRequest, "request body: %v", err)
		}
		if dec.More() {
			return nil, errorf(http.StatusBadRequest, "request body: more than one JSON document")
		}
	}
	row, d, err := s.watcher.Create(product, req.Key, c.tok.Name)
	if err != nil {
		return nil, nextError(err)
	}
	out := api.CreatedRelease{Number: row.Number}
	c.detail = fmt.Sprintf("release %d made from the registry", row.Number)
	if d.Held != "" {
		out.Bypassed = d.Text
		c.detail += ", around: " + d.Text
	}
	c.status = http.StatusCreated
	return out, nil
}

// nextError answers a refusal of the watcher with its status and reason;
// any other error is internal.
func nextError(err error) error {
	status, reason := 0, ""
	switch {
	case errors.Is(err, intake.ErrNoRegistry):
		status, reason = http.StatusConflict, api.ReasonNoRegistry
	case errors.Is(err, intake.ErrSetChanged):
		status, reason = http.StatusConflict, api.ReasonSetChanged
	case errors.Is(err, intake.ErrNothingNew):
		status, reason = http.StatusConflict, api.ReasonNothingNew
	case errors.Is(err, intake.ErrCannotBeMade):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, intake.ErrNotRead):
		status = http.StatusServiceUnavailable
	default:
		return err
	}
	return &httpError{status: status, message: err.Error(), reason: reason}
}
