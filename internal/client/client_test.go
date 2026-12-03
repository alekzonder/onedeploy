package client

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/server"
	"github.com/alekzonder/onedeploy/internal/server/config"
	"github.com/alekzonder/onedeploy/internal/store"
)

// master is a real server over a store in a temporary directory; it returns
// its URL and a user token.
func master(t *testing.T) (string, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "onedeploy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{TLS: config.TLS{Off: true}, AgentTimeout: 90 * time.Second, Products: map[string]config.Product{
		"crafter": {Environments: map[string]config.Environment{"testing": {Deploy: config.DeployAuto}}},
	}}
	s := server.New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	tok, _, err := st.CreateToken(store.KindUser, "alice", nil)
	if err != nil {
		t.Fatal(err)
	}
	return ts.URL, tok
}

func TestClientError(t *testing.T) {
	url, tok := master(t)
	c, err := New(url, tok, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []api.Release
	err = c.Do(context.Background(), "GET", "/api/v1/products/nosuch/releases", nil, &out)
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("%T %v", err, err)
	}
	if ce.Status != 404 || !strings.Contains(ce.Message, "nosuch") {
		t.Fatalf("%+v", ce)
	}
	if !IsStatus(err, 404) || IsStatus(err, 401) || IsStatus(errors.New("x"), 404) {
		t.Error("IsStatus")
	}
	if !strings.Contains(err.Error(), ce.Message) {
		t.Errorf("Error() = %q", err.Error())
	}
}

func TestClientSendsAndDecodes(t *testing.T) {
	url, tok := master(t)
	c, err := New(url+"/", tok, "")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../examples/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var res api.PushResult
	if err := c.Send(context.Background(), "POST", "/api/v1/products/crafter/releases", "application/yaml", bytes.NewReader(doc), &res); err != nil {
		t.Fatal(err)
	}
	if res.Number != 1 || !res.Added {
		t.Fatalf("%+v", res)
	}
	var one api.Release
	if err := c.Do(context.Background(), "GET", "/api/v1/products/crafter/releases/latest", nil, &one); err != nil {
		t.Fatal(err)
	}
	if one.Number != 1 || one.Document != string(doc) {
		t.Fatalf("%+v", one)
	}
	bad, _ := New(url, "od_wrong", "")
	err = bad.Do(context.Background(), "GET", "/api/v1/products/crafter/releases", nil, nil)
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != 401 || strings.Contains(err.Error(), "od_wrong") {
		t.Fatalf("bad token: %v", err)
	}
}

func TestClientTrustsTheCAFile(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer od_x" || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(400)
			return
		}
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"echo":"` + in["say"] + `"}`))
	}))
	defer ts.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	if err := os.WriteFile(ca, pemData, 0o600); err != nil {
		t.Fatal(err)
	}

	plain, err := New(ts.URL, "od_x", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.Do(context.Background(), "POST", "/x", map[string]string{"say": "hi"}, nil); err == nil {
		t.Fatal("an unknown CA was trusted")
	}
	c, err := New(ts.URL, "od_x", ca)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := c.Do(context.Background(), "POST", "/x", map[string]string{"say": "hi"}, &out); err != nil {
		t.Fatal(err)
	}
	if out["echo"] != "hi" {
		t.Fatalf("%+v", out)
	}
}

func TestNewChecksItsArguments(t *testing.T) {
	for _, c := range []struct{ server, ca, want string }{
		{"ftp://host", "", "http or https"},
		{"http://", "", "host"},
		{"http://127.0.0.1:8443", "/x/ca.pem", "https"},
		{"https://127.0.0.1:8443", filepath.Join(t.TempDir(), "missing.pem"), "missing.pem"},
	} {
		if _, err := New(c.server, "od_x", c.ca); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("New(%q, %q): %v, want %q", c.server, c.ca, err, c.want)
		}
	}
}

func TestClientRawAnswer(t *testing.T) {
	url, tok := master(t)
	c, err := New(url, tok, "")
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := c.Do(context.Background(), "GET", "/api/v1/products/crafter/releases", nil, &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw) != "[]\n" {
		t.Errorf("raw %q", raw)
	}
}

func TestClientAnswerWithHeaders(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Onedeploy-Pinned", "web=12")
		_, _ = io.WriteString(w, "format: 1\n")
	}))
	defer ts.Close()
	c, err := New(ts.URL, "od_x", "")
	if err != nil {
		t.Fatal(err)
	}
	var ans Answer
	if err := c.Do(context.Background(), "GET", "/", nil, &ans); err != nil {
		t.Fatal(err)
	}
	if string(ans.Body) != "format: 1\n" || ans.Header.Get("X-Onedeploy-Pinned") != "web=12" {
		t.Errorf("%q %v", ans.Body, ans.Header)
	}
}

func TestClientSendsItsHeaders(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Onedeploy-Session"))
	}))
	defer ts.Close()
	c, err := New(ts.URL, "od_x", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"s1", ""} {
		c.SetHeader("X-Onedeploy-Session", v)
		if err := c.Do(context.Background(), "GET", "/", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(got, ",") != "s1," {
		t.Errorf("%q", got)
	}
}

func TestClientErrorReason(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"the plan was not built","reason":"agents_busy"}`))
	}))
	defer ts.Close()
	c, err := New(ts.URL, "od_x", "")
	if err != nil {
		t.Fatal(err)
	}
	var ce *Error
	if err := c.Do(context.Background(), "GET", "/", nil, nil); !errors.As(err, &ce) || ce.Reason != "agents_busy" || ce.Message != "the plan was not built" {
		t.Errorf("%+v", err)
	}
}
