package server

import (
	"context"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alekzonder/onedeploy/internal/api"
)

// Automation is what the server asks of the master's automation: the
// reconciler.
type Automation interface {
	// Preview says what automation would do now with the pair, by the
	// rules of its passes, and builds the plan it would act on, without
	// storing or applying it; the plan is nil when there is none to show.
	// Its errors are those of the planner's Build.
	Preview(ctx context.Context, product, environment string) (*api.Plan, *api.AutomationPreview, error)
	// Trigger asks for a reconciliation of the pair: a pin changed or hold
	// was cleared. It must not block.
	Trigger(product, environment string)
	// Recheck is Trigger for a pass that also builds again a plan that
	// failed its checks for the same target and agents: the secrets
	// check saw a change. It must not block.
	Recheck(product, environment string)
}

// SetAutomation gives the server its automation; until it is called (or
// with nil) resume shows no plan and nothing is triggered.
func (s *Server) SetAutomation(a Automation) {
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	s.automation = a
}

func (s *Server) auto() Automation {
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	return s.automation
}

// trigger asks automation, if any, to reconcile the pair.
func (s *Server) trigger(pair api.Pair) {
	if a := s.auto(); a != nil {
		a.Trigger(pair.Product, pair.Environment)
	}
}

// recheck asks automation, if any, to reconcile the pair and to build
// again a plan that failed its checks (see Automation.Recheck).
func (s *Server) recheck(pair api.Pair) {
	if a := s.auto(); a != nil {
		a.Recheck(pair.Product, pair.Environment)
	}
}

// maxHoldReason is the longest reason of a hold, in characters.
const maxHoldReason = 256

func checkHoldReason(r string) error {
	if strings.IndexFunc(r, unicode.IsControl) >= 0 {
		return errorf(http.StatusBadRequest, "reason must not hold control characters")
	}
	if utf8.RuneCountInString(r) > maxHoldReason {
		return errorf(http.StatusBadRequest, "reason is longer than %d characters", maxHoldReason)
	}
	return nil
}

// holdText is "by <name>: <reason>", or "by <name>" without a reason.
func holdText(by, reason string) string {
	if reason == "" {
		return "by " + by
	}
	return "by " + by + ": " + reason
}

// hold puts a pair on hold by the token's name. A pair on hold already
// keeps its first holder and reason: the answer gives them, with already.
func (s *Server) hold(c *call) (any, error) {
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	var req api.HoldRequest
	if err := c.decode(&req); err != nil {
		return nil, err
	}
	if err := checkHoldReason(req.Reason); err != nil {
		return nil, err
	}
	paused, changed, err := s.deployer.Pause(pair, c.tok.Name, req.Reason)
	if err != nil {
		return nil, err
	}
	if paused != nil {
		c.detail = "deployment paused: " + paused.Recovery.PauseReason
		return api.HoldResult{DeploymentID: paused.ID, By: paused.Recovery.PauseBy, Reason: paused.Recovery.PauseReason, Already: !changed}, nil
	}
	holder, set, err := s.st.PutOnHold(pair.Product, pair.Environment, c.tok.Name, req.Reason)
	if err != nil {
		return nil, err
	}
	switch {
	case !set:
		c.detail = "already on hold " + holdText(holder.By, holder.Reason)
	case req.Reason != "":
		c.detail = "hold: " + req.Reason
	default:
		c.detail = "hold"
	}
	return api.HoldResult{By: holder.By, Reason: holder.Reason, Already: !set}, nil
}

// resume gives a pair on hold back to automation. Without confirm it
// changes nothing, is not audited, and answers what automation will do
// after the resume, with the plan it would act on (when the pair is on
// hold and the master runs automation); with confirm it clears hold and
// triggers automation.
func (s *Server) resume(c *call) (any, error) {
	var req api.ResumeRequest
	if err := c.decode(&req); err != nil {
		return nil, err
	}
	// A question is not audited, also when the pair is unknown (a read of
	// an unknown pair is not audited either).
	c.unaudited = !req.Confirm
	pair, err := s.pair(c)
	if err != nil {
		return nil, err
	}
	running, err := s.st.RunningDeployments()
	if err != nil {
		return nil, err
	}
	for i := range running {
		dep := &running[i]
		if dep.Product != pair.Product || dep.Environment != pair.Environment || dep.Recovery == nil || dep.Recovery.PausedAt == nil {
			continue
		}
		res := api.ResumeResult{DeploymentID: dep.ID, Hold: !req.Confirm || dep.Recovery.KeepHold}
		if req.Confirm {
			err := s.deployer.Unpause(dep, func() {
				if a, ok := s.auto().(interface {
					CheckReplacement(context.Context, string, string)
				}); ok && !res.Hold {
					ctx, cancel := context.WithTimeout(s.lifetime, s.cfg.CheckTimeout+s.planGrace)
					defer cancel()
					a.CheckReplacement(ctx, pair.Product, pair.Environment)
				}
			})
			if err != nil {
				return nil, err
			}
			res.Resumed = true
			c.detail = "deployment resumed"
		}
		return res, nil
	}
	if !req.Confirm {
		es, err := s.st.EnvState(pair.Product, pair.Environment)
		if err != nil {
			return nil, err
		}
		res := api.ResumeResult{Hold: es.Hold}
		if a := s.auto(); a != nil && es.Hold {
			if res.Plan, res.Automation, err = s.preview(c, a, pair); err != nil {
				return nil, err
			}
		}
		return res, nil
	}
	cleared, err := s.st.ChangeHold(pair.Product, pair.Environment, false, "", "")
	if err != nil {
		return nil, err
	}
	c.detail = "not on hold"
	res := api.ResumeResult{Resumed: cleared}
	if cleared {
		c.detail = "hold cleared"
		// What automation will do, by the same rules as the question,
		// now that hold is cleared and before the pass starts; the hold is
		// cleared whatever the preview says, so its error is only logged.
		if a := s.auto(); a != nil {
			if _, res.Automation, err = s.preview(c, a, pair); err != nil {
				s.log.Warn("resume: automation could not say what it will do", "product", pair.Product,
					"environment", pair.Environment, "error", err)
				res.Automation = nil
			}
		}
		s.trigger(pair)
	}
	return res, nil
}

// preview asks automation what it would do, with its plan, within the
// bound of a plan.
func (s *Server) preview(c *call, a Automation, pair api.Pair) (*api.Plan, *api.AutomationPreview, error) {
	bound := s.cfg.CheckTimeout + s.planGrace
	ctx, cancel := context.WithTimeout(c.r.Context(), bound)
	defer cancel()
	p, what, err := a.Preview(ctx, pair.Product, pair.Environment)
	if err != nil {
		return nil, nil, s.buildError(err, bound)
	}
	return p, what, nil
}
