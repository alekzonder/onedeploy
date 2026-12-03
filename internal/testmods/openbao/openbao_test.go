package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alekzonder/onedeploy/internal/secrets"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestStandInServesTheProvider: a version written with the KV v2 write
// route is what the secrets provider of the master (its versions) and of
// the agent (its value) read; another token is refused; the log holds
// neither the value nor the token.
func TestStandInServesTheProvider(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("s.stand-in\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	masterFile := filepath.Join(dir, "master-token")
	if err := os.WriteFile(masterFile, []byte("s.master-meta\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addrFile := filepath.Join(dir, "addr")
	ctx, cancel := context.WithCancel(context.Background())
	var log syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--token-file", tokenFile, "--metadata-token-file", masterFile, "--addr-file", addrFile}, &log)
	}()
	var addr string
	for deadline := time.Now().Add(10 * time.Second); addr == ""; {
		if raw, err := os.ReadFile(addrFile); err == nil {
			addr = strings.TrimSpace(string(raw))
		} else if time.Now().After(deadline) {
			t.Fatalf("no address:\n%s", log.String())
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	write := func(token, value string) int {
		req, err := http.NewRequest("POST", "http://"+addr+"/v1/kv/data/onedeploy/shop/testing/web/db_password",
			strings.NewReader(`{"data":{"value":"`+value+`"}}`))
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
	if code := write("s.other", "v-refused"); code != http.StatusForbidden {
		t.Errorf("another token: %d", code)
	}
	for _, v := range []string{"v-one", "v-two"} {
		if code := write("s.stand-in", v); code != http.StatusOK {
			t.Fatalf("write %s: %d", v, code)
		}
	}
	o, err := secrets.NewOpenBao(map[string]any{"addr": "http://" + addr, "token_file": tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	path := "onedeploy/shop/testing/web/db_password"
	if n, err := o.Latest(context.Background(), path); err != nil || n != 2 {
		t.Errorf("Latest: %d %v", n, err)
	}
	// The master's token reads the versions, not a value.
	master, err := secrets.NewOpenBao(map[string]any{"addr": "http://" + addr, "token_file": masterFile})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := master.Latest(context.Background(), path); err != nil || n != 2 {
		t.Errorf("Latest with the master's token: %d %v", n, err)
	}
	if v, err := master.Read(context.Background(), path, 1); err == nil {
		t.Errorf("the master's token read a value: %d bytes", len(v))
	}
	if code := write("s.master-meta", "v-master"); code != http.StatusForbidden {
		t.Errorf("a write with the master's token: %d", code)
	}
	if v, err := o.Read(context.Background(), path, 1); err != nil || string(v) != "v-one" {
		t.Errorf("Read 1: %q %v", v, err)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit %d:\n%s", code, log.String())
	}
	checkStandInLog(t, log.String())
}

// checkStandInLog checks that the log of the stand-in holds no value and
// no token, and the role of the token of each kind of request.
func checkStandInLog(t *testing.T, log string) {
	t.Helper()
	for _, secret := range []string{"v-one", "v-two", "v-refused", "v-master", "s.stand-in", "s.other", "s.master-meta"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	for _, line := range []string{
		`POST "/v1/kv/data/onedeploy/shop/testing/web/db_password" 403 token=none`,
		`POST "/v1/kv/data/onedeploy/shop/testing/web/db_password" 403 token=metadata`,
		`GET "/v1/kv/data/onedeploy/shop/testing/web/db_password?version=1" 403 token=metadata`,
		`GET "/v1/kv/data/onedeploy/shop/testing/web/db_password?version=1" 200 token=full`,
		`GET "/v1/kv/metadata/onedeploy/shop/testing/web/db_password" 200 token=metadata`,
	} {
		if !strings.Contains(log, line) {
			t.Errorf("the log has no %s:\n%s", line, log)
		}
	}
}

func TestStandInUsage(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("s.x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{},
		{"--token-file", tokenFile, "--listen", "0.0.0.0:0"},
		{"--token-file", tokenFile, "--mount", "a/b"},
		{"--token-file", tokenFile, "extra"},
		{"--token-file", filepath.Join(t.TempDir(), "missing")},
		{"--token-file", tokenFile, "--metadata-token-file", tokenFile},
		{"--token-file", tokenFile, "--metadata-token-file", filepath.Join(t.TempDir(), "missing")},
	} {
		var out bytes.Buffer
		if code := run(context.Background(), args, &out); code != 2 {
			t.Errorf("%q: exit %d %s", args, code, out.String())
		}
	}
}
