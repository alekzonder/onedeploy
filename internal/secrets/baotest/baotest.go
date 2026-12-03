// Package baotest is a stand-in for OpenBao in tests and in the local
// demo: one KV version 2 mount in memory, enough for the secrets provider
// (internal/secrets) and for writing a new version the way the OpenBao
// API does. It accepts one token for everything (the agent's, which reads
// values) and, when set, a second one for the metadata only (the
// master's, as in docs/secrets.md); any other request gets 403.
//
//	GET  /v1/<mount>/metadata/<path>          the versions of an entry
//	GET  /v1/<mount>/data/<path>?version=<n>  one version's fields
//	POST /v1/<mount>/data/<path>              {"data":{...}}: a new version
//
// A read of data without a version is refused (400): the agent always
// names the version it reads.
package baotest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Version is one version of an entry.
type Version struct {
	Deleted, Destroyed bool
	Fields             map[string]any // nil: no data
}

// Server is a KV version 2 mount in memory: entries by path, their
// versions by number. It records every request.
type Server struct {
	mu        sync.Mutex
	mount     string
	token     string // reads and writes everything
	metaToken string // reads metadata only; "" when none
	entries   map[string]map[int]Version
	requests  []string // "METHOD path?query" of every request
	tokens    []string // the token of every request
	noVersion func(path string)
}

// New returns a mount named mount that accepts the token.
func New(mount, token string) *Server {
	return &Server{mount: mount, token: token, entries: map[string]map[int]Version{}}
}

// Start serves a mount "kv" with the token on a loopback httptest server
// for the test, closed when the test ends. A read of data without a
// version fails the test.
func Start(t testing.TB, token string) (*Server, *httptest.Server) {
	s := New("kv", token)
	s.noVersion = func(path string) { t.Errorf("baotest: a data request without a version: %s", path) }
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, ts
}

// Put stores version n of the entry at path.
func (s *Server) Put(path string, n int, v Version) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries[path] == nil {
		s.entries[path] = map[int]Version{}
	}
	s.entries[path][n] = v
}

// Write stores the fields as the next version of the entry at path and
// returns its number, as a POST does.
func (s *Server) Write(path string, fields map[string]any) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(path, fields)
}

func (s *Server) writeLocked(path string, fields map[string]any) int {
	n := 1
	for v := range s.entries[path] {
		n = max(n, v+1)
	}
	if s.entries[path] == nil {
		s.entries[path] = map[int]Version{}
	}
	s.entries[path][n] = Version{Fields: fields}
	return n
}

// SetToken makes the server accept another token (a rotation).
func (s *Server) SetToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = token
}

// SetMetadataToken makes the server accept a second token, for GET of
// metadata only: data read or written with it gets 403, as with the policy
// of the master's token in docs/secrets.md.
func (s *Server) SetMetadataToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metaToken = token
}

// Role names what a token may do: "full", "metadata", or "" for a token
// the server does not accept.
func (s *Server) Role(token string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roleLocked(token)
}

func (s *Server) roleLocked(token string) string {
	switch token {
	case "":
		return ""
	case s.token:
		return RoleFull
	case s.metaToken:
		return RoleMetadata
	}
	return ""
}

// The roles of the tokens.
const (
	RoleFull     = "full"
	RoleMetadata = "metadata"
)

// Requests are the requests received, "METHOD path?query", in order.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Tokens are the tokens the requests carried, in order.
func (s *Server) Tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.tokens...)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		req += "?" + r.URL.RawQuery
	}
	s.requests = append(s.requests, req)
	s.tokens = append(s.tokens, r.Header.Get("X-Vault-Token"))
	metadata, isMetadata := strings.CutPrefix(r.URL.Path, "/v1/"+s.mount+"/metadata/")
	data, isData := strings.CutPrefix(r.URL.Path, "/v1/"+s.mount+"/data/")
	switch s.roleLocked(r.Header.Get("X-Vault-Token")) {
	case RoleFull:
	case RoleMetadata:
		if r.Method != http.MethodGet || !isMetadata {
			writeError(w, http.StatusForbidden, "permission denied")
			return
		}
	default:
		writeError(w, http.StatusForbidden, "permission denied")
		return
	}
	switch {
	case r.Method == http.MethodGet && isMetadata && metadata != "":
		s.metadata(w, metadata)
	case r.Method == http.MethodGet && isData && data != "":
		s.data(w, data, r.URL.Query().Get("version"))
	case r.Method == http.MethodPost && isData && data != "":
		s.write(w, r, data)
	case isMetadata || isData:
		writeError(w, http.StatusMethodNotAllowed, "unsupported operation")
	default:
		writeError(w, http.StatusNotFound, "")
	}
}

func (s *Server) metadata(w http.ResponseWriter, path string) {
	e, ok := s.entries[path]
	if !ok {
		writeError(w, http.StatusNotFound, "")
		return
	}
	versions := map[string]any{}
	current := 0
	for n, v := range e {
		dt := ""
		if v.Deleted {
			dt = "2026-12-01T10:00:00Z"
		}
		versions[strconv.Itoa(n)] = map[string]any{"created_time": "2026-11-01T10:00:00Z", "deletion_time": dt, "destroyed": v.Destroyed}
		current = max(current, n)
	}
	writeJSON(w, map[string]any{"data": map[string]any{"current_version": current, "versions": versions}})
}

func (s *Server) data(w http.ResponseWriter, path, ver string) {
	n, err := strconv.Atoi(ver)
	if err != nil {
		if s.noVersion != nil {
			s.noVersion(path)
		}
		writeError(w, http.StatusBadRequest, "this stand-in serves only a named version")
		return
	}
	v, ok := s.entries[path][n]
	if !ok || v.Deleted || v.Destroyed {
		writeError(w, http.StatusNotFound, "")
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{"data": v.Fields, "metadata": map[string]any{"version": n}}})
}

// write takes {"data":{...}} and stores it as the next version.
func (s *Server) write(w http.ResponseWriter, r *http.Request, path string) {
	var body struct {
		Data map[string]any `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || json.Unmarshal(raw, &body) != nil || body.Data == nil {
		writeError(w, http.StatusBadRequest, `the body must be {"data":{...}}`)
		return
	}
	n := s.writeLocked(path, body.Data)
	writeJSON(w, map[string]any{"data": map[string]any{"version": n, "created_time": "2026-11-01T10:00:00Z",
		"deletion_time": "", "destroyed": false}})
}

func writeError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	errs := []string{}
	if msg != "" {
		errs = append(errs, msg)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": errs})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
