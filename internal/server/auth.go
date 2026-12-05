package server

import (
	"net/http"
	"slices"
	"strings"

	"github.com/alekzonder/onedeploy/internal/store"
)

// authenticate finds the token of a request and checks that the route
// allows it. It returns the token also when the route refuses it (403), so
// that the refusal is audited under its name. A token never appears in an
// error.
func (s *Server) authenticate(r *http.Request, rt route) (*store.Token, error) {
	plain, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	plain = strings.TrimSpace(plain)
	if !ok || plain == "" {
		return nil, errorf(http.StatusUnauthorized, "a token is required: send it as Authorization: Bearer <token>")
	}
	tok, err := s.st.LookupToken(plain)
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, errorf(http.StatusUnauthorized, "the token is unknown or revoked")
	}
	if !slices.Contains(rt.kinds, tok.Kind) {
		return tok, errorf(http.StatusForbidden, "%s token may not call %s %s", tok.Kind.WithArticle(), r.Method, r.URL.Path)
	}
	if tok.Kind == store.KindPublisher {
		if product := r.PathValue("product"); product != tok.Name {
			return tok, errorf(http.StatusForbidden, "the publisher token of %s may report the builds of %s only, not of %s", tok.Name, tok.Name, product)
		}
	}
	return tok, nil
}
