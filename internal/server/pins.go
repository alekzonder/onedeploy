package server

import (
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/names"
)

// maxPinVersion is the longest version a pin may name, in characters.
const maxPinVersion = 128

// pinService returns the pair and the service of a pin route: the pair
// must be configured (404), the service must be a valid name (400); it
// need not exist in any release.
func (s *Server) pinService(c *call) (api.Pair, string, error) {
	pair, err := s.pair(c)
	if err != nil {
		return pair, "", err
	}
	service := c.r.PathValue("service")
	if err := names.Check("service", service); err != nil {
		return pair, "", errorf(http.StatusBadRequest, "%v", err)
	}
	return pair, service, nil
}

// checkPinVersion checks the version of a pin as the artifact version of
// a state is checked, and its length.
func checkPinVersion(v string) error {
	if err := names.CheckArtifact("version", v); err != nil {
		return errorf(http.StatusBadRequest, "%v", err)
	}
	if utf8.RuneCountInString(v) > maxPinVersion {
		return errorf(http.StatusBadRequest, "version is longer than %d characters", maxPinVersion)
	}
	return nil
}

// listPins lists the pins of a pair, by service.
func (s *Server) listPins(c *call) (any, error) {
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	return s.st.PinList(pair.Product, pair.Environment)
}

// setPin pins a service of a pair to a version, replacing its pin, and
// triggers automation.
func (s *Server) setPin(c *call) (any, error) {
	pair, service, err := s.pinService(c)
	if err != nil {
		return nil, err
	}
	if s.cfg.Products[pair.Product].Environments[pair.Environment].RequireDeployConfig {
		return nil, errorf(http.StatusConflict, "%s/%s requires a verified deploy-config; pins cannot override its versions", pair.Product, pair.Environment)
	}
	var req api.PinRequest
	if err := c.decode(&req); err != nil {
		return nil, err
	}
	if err := checkPinVersion(req.Version); err != nil {
		return nil, err
	}
	if err := s.st.SetPin(pair.Product, pair.Environment, service, req.Version, c.tok.Name); err != nil {
		return nil, err
	}
	c.detail = fmt.Sprintf("pin %s to version %s", service, req.Version)
	s.trigger(pair)
	list, err := s.st.PinList(pair.Product, pair.Environment)
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.Service == service {
			return p, nil
		}
	}
	return nil, fmt.Errorf("the pin of %s on %s/%s was stored but cannot be read back", service, pair.Product, pair.Environment)
}

// removePin removes the pin of a service; a service that was not pinned
// is not an error. A removal triggers automation.
func (s *Server) removePin(c *call) (any, error) {
	pair, service, err := s.pinService(c)
	if err != nil {
		return nil, err
	}
	removed, err := s.st.DeletePin(pair.Product, pair.Environment, service)
	if err != nil {
		return nil, err
	}
	c.detail = service + " was not pinned"
	if removed {
		c.detail = "unpin " + service
		s.trigger(pair)
	}
	return api.UnpinResult{Removed: removed}, nil
}
