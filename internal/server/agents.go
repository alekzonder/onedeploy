package server

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/store"
)

// agents returns every registered agent, by name, with Online filled.
func (s *Server) agents() ([]api.Agent, error) {
	all, err := s.st.Agents()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(all, func(a, b api.Agent) int { return strings.Compare(a.Name, b.Name) })
	for i := range all {
		all[i].Online = s.queue.Online(all[i])
	}
	if all == nil {
		all = []api.Agent{}
	}
	return all, nil
}

func (s *Server) listAgents(*call) (any, error) {
	return s.agents()
}

func (s *Server) disableAgent(c *call) (any, error) { return s.setDisabled(c, true) }

func (s *Server) enableAgent(c *call) (any, error) { return s.setDisabled(c, false) }

// setDisabled disables or enables an agent and answers it as it is now.
func (s *Server) setDisabled(c *call, disabled bool) (any, error) {
	name := c.r.PathValue("name")
	err := s.st.SetAgentDisabled(name, disabled)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errorf(http.StatusNotFound, "there is no agent %s", name)
	}
	if err != nil {
		return nil, err
	}
	a, err := s.st.Agent(name)
	if err != nil {
		return nil, err
	}
	a.Online = s.queue.Online(*a)
	c.detail = fmt.Sprintf("agent %s enabled", name)
	if disabled {
		c.detail = fmt.Sprintf("agent %s disabled", name)
	}
	return a, nil
}
