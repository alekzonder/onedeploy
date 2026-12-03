// Command onedeploy-test-openbao is a stand-in for OpenBao for the local
// demo (make demo) when the image openbao/openbao is not present: one KV
// version 2 mount in memory (internal/secrets/baotest) on a loopback
// address, plain HTTP, that accepts one token. It serves the metadata of
// an entry, one version's data, and the write of a new version
// (POST /v1/<mount>/data/<path> with {"data":{...}}), so that the same
// curl works against a real OpenBao. It is a test helper, not part of a
// release.
//
//	onedeploy-test-openbao --token-file <file> [--listen 127.0.0.1:0] [--mount kv] [--addr-file <path>]
//
// --listen must be a loopback address; --addr-file receives the address it
// listens on (host:port) once it accepts connections. It logs one line per
// request to stderr (the method, the path and the status, never a body or
// a token) and ends on SIGTERM or SIGINT.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alekzonder/onedeploy/internal/fsutil"
	"github.com/alekzonder/onedeploy/internal/secrets/baotest"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

// run is the command: 0 when it ended on a signal, 1 when it failed, 2 on
// a usage error.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	fl := flag.NewFlagSet("onedeploy-test-openbao", flag.ContinueOnError)
	fl.SetOutput(stderr)
	listen := fl.String("listen", "127.0.0.1:0", "the loopback address to listen on")
	tokenFile := fl.String("token-file", "", "a file holding the one token accepted, on one line (required)")
	mount := fl.String("mount", "kv", "the name of the KV version 2 mount")
	addrFile := fl.String("addr-file", "", "a file to write the address listened on to, once it accepts connections")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	usage := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "onedeploy-test-openbao: "+format+"\n", a...)
		return 2
	}
	switch {
	case fl.NArg() > 0:
		return usage("unexpected argument %q", fl.Arg(0))
	case *tokenFile == "":
		return usage("--token-file is required")
	case *mount == "" || strings.Contains(*mount, "/"):
		return usage("--mount %q: want one path component", *mount)
	}
	if err := checkLoopback(*listen); err != nil {
		return usage("--listen: %v", err)
	}
	raw, err := os.ReadFile(*tokenFile)
	if err != nil {
		return usage("--token-file: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return usage("--token-file %s is empty", *tokenFile)
	}
	if err := serve(ctx, *listen, baotest.New(*mount, token), *addrFile, stderr); err != nil {
		fmt.Fprintf(stderr, "onedeploy-test-openbao: %v\n", err)
		return 1
	}
	return 0
}

// checkLoopback accepts host:port whose host is localhost or a loopback
// address: the stand-in speaks plain HTTP.
func checkLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("%q is not a loopback address: the stand-in speaks plain HTTP", addr)
}

func serve(ctx context.Context, listen string, h http.Handler, addrFile string, stderr io.Writer) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: logRequests(h, stderr), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	addr := ln.Addr().String()
	fmt.Fprintf(stderr, "%s listening on %s\n", stamp(), addr)
	if addrFile != "" {
		if err := fsutil.WriteFileAtomic(addrFile, []byte(addr+"\n"), 0o644); err != nil {
			_ = srv.Close()
			return fmt.Errorf("--addr-file: %w", err)
		}
	}
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	fmt.Fprintf(stderr, "%s stopping\n", stamp())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func stamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// status keeps the status of an answer for the log.
type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *status) Write(p []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(p)
}

// logRequests logs the method, the path with its query and the status of
// every request: never a body (a secret's value) or a header (the token).
func logRequests(next http.Handler, w io.Writer) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		rec := &status{ResponseWriter: rw}
		next.ServeHTTP(rec, req)
		if rec.code == 0 {
			rec.code = http.StatusOK
		}
		fmt.Fprintf(w, "%s %s %q %d\n", stamp(), req.Method, req.URL.RequestURI(), rec.code)
	})
}
