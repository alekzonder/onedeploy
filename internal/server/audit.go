package server

import (
	"errors"

	"github.com/alekzonder/onedeploy/internal/api"
)

// audit writes a call of an audited route to the audit log under the name
// of its token. A failure to write is logged; the answer stays.
func (s *Server) audit(rt route, c *call, callErr error) {
	e := api.AuditEntry{
		Token:       c.tok.Name,
		TokenKind:   string(c.tok.Kind),
		Action:      rt.audit,
		Product:     c.r.PathValue("product"),
		Environment: c.r.PathValue("environment"),
		Detail:      c.detail,
		OK:          callErr == nil,
	}
	if c.pair != nil {
		e.Product, e.Environment = c.pair.Product, c.pair.Environment
	}
	if callErr != nil && e.Detail == "" {
		var he *httpError
		if errors.As(callErr, &he) {
			e.Detail = he.message
		} else {
			e.Detail = "internal error"
		}
	}
	if rt.audit == auditHello && !e.OK && s.sameRefusal(e) {
		return
	}
	if err := s.st.Audit(e); err != nil {
		s.log.Error("write the audit log", "action", rt.audit, "token", c.tok.Name, "error", err)
	}
}

// auditHello is the audit action of an agent's hello.
const auditHello = "agent.hello"

// sameRefusal reports whether the refused call e repeats the newest audit
// entry of its token: an agent retries a refused hello on and on, and the
// audit log keeps one entry per change of the reason, not one per try.
func (s *Server) sameRefusal(e api.AuditEntry) bool {
	last, err := s.st.LastAudit(e.TokenKind, e.Token)
	if err != nil {
		s.log.Error("read the audit log", "token", e.Token, "error", err)
		return false
	}
	return last != nil && !last.OK && last.Action == e.Action && last.Detail == e.Detail
}
