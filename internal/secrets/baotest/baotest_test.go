package baotest

import (
	"net/http"
	"strings"
	"testing"
)

// TestMetadataTokenReadsMetadataOnly: the second token reads the versions
// of an entry and nothing else; the first does everything; others get
// nothing.
func TestMetadataTokenReadsMetadataOnly(t *testing.T) {
	s, ts := Start(t, "s.agent")
	s.SetMetadataToken("s.master")
	s.Write("onedeploy/shop/testing/web/db", map[string]any{"value": "v"})
	do := func(method, path, token string) int {
		t.Helper()
		var body *strings.Reader
		if method == http.MethodPost {
			body = strings.NewReader(`{"data":{"value":"w"}}`)
		} else {
			body = strings.NewReader("")
		}
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Vault-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	const meta, data = "/v1/kv/metadata/onedeploy/shop/testing/web/db", "/v1/kv/data/onedeploy/shop/testing/web/db"
	for _, c := range []struct {
		method, path, token string
		want                int
	}{
		{"GET", meta, "s.master", 200},
		{"GET", data + "?version=1", "s.master", 403},
		{"POST", data, "s.master", 403},
		{"GET", meta, "s.agent", 200},
		{"GET", data + "?version=1", "s.agent", 200},
		{"POST", data, "s.agent", 200},
		{"GET", meta, "s.other", 403},
		{"GET", meta, "", 403},
	} {
		if got := do(c.method, c.path, c.token); got != c.want {
			t.Errorf("%s %s with %s: %d, want %d", c.method, c.path, c.token, got, c.want)
		}
	}
	if s.Role("s.master") != RoleMetadata || s.Role("s.agent") != RoleFull || s.Role("s.other") != "" || s.Role("") != "" {
		t.Errorf("roles %q %q %q", s.Role("s.master"), s.Role("s.agent"), s.Role("s.other"))
	}
}
