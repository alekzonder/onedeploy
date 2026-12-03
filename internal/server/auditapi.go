package server

import "github.com/alekzonder/onedeploy/internal/api"

// listAudit lists the audit log, newest first; ?product= and ?environment=
// filter, ?limit= as for every listing. Reading it is not audited.
func (s *Server) listAudit(c *call) (any, error) {
	n, err := limit(c)
	if err != nil {
		return nil, err
	}
	q := c.r.URL.Query()
	entries, err := s.st.AuditEntries(q.Get("product"), q.Get("environment"), n)
	if err != nil {
		return nil, err
	}
	if entries == nil {
		entries = []api.AuditEntry{}
	}
	return entries, nil
}
