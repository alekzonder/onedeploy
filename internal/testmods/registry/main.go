// Command onedeploy-test-registry is a docker registry for the demo and
// the tests that run on a real docker (make demo, make e2e): the Registry
// HTTP API v2 on a loopback address, plain HTTP, without auth, enough for
// docker push and pull and for the product's registry client. It keeps
// its content in a directory. It is a test helper, not part of a release.
//
//	onedeploy-test-registry --dir <dir> [--listen 127.0.0.1:0] [--addr-file <path>]
//
// --listen must be a loopback address; --addr-file receives the address it
// listens on (host:port) once it accepts connections. It logs one line per
// request to stderr and ends on SIGTERM or SIGINT.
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
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

// run is the command: 0 when it ended on a signal, 1 when it failed, 2 on
// a usage error.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	fl := flag.NewFlagSet("onedeploy-test-registry", flag.ContinueOnError)
	fl.SetOutput(stderr)
	listen := fl.String("listen", "127.0.0.1:0", "the loopback address to listen on")
	dir := fl.String("dir", "", "the directory of the registry's content (required)")
	addrFile := fl.String("addr-file", "", "a file to write the address listened on to, once it accepts connections")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() > 0 {
		fmt.Fprintf(stderr, "onedeploy-test-registry: unexpected argument %q\n", fl.Arg(0))
		return 2
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "onedeploy-test-registry: --dir is required")
		return 2
	}
	if err := checkLoopback(*listen); err != nil {
		fmt.Fprintf(stderr, "onedeploy-test-registry: --listen: %v\n", err)
		return 2
	}
	if err := serve(ctx, *listen, *dir, *addrFile, stderr); err != nil {
		fmt.Fprintf(stderr, "onedeploy-test-registry: %v\n", err)
		return 1
	}
	return 0
}

// checkLoopback accepts host:port whose host is localhost or a loopback
// address: the registry has no auth and speaks plain HTTP.
func checkLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	return fmt.Errorf("%q is not a loopback address: the registry has no auth and speaks plain HTTP", addr)
}

func serve(ctx context.Context, listen, dir, addrFile string, stderr io.Writer) error {
	reg, err := newServer(dir)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: logRequests(reg, stderr), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	addr := ln.Addr().String()
	fmt.Fprintf(stderr, "%s listening on %s, content in %s\n", stamp(), addr, dir)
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

// recorder keeps the status and the size of an answer for the log.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

// logRequests logs one line per request: the method, the path and query,
// the status, the bytes received and sent, the Content-Range and
// Content-Type sent by the client when there are, and the time taken.
func logRequests(next http.Handler, w io.Writer) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: rw}
		body := &countingReader{r: req.Body}
		req.Body = body
		next.ServeHTTP(rec, req)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		var extra strings.Builder
		if v := req.Header.Get("Content-Range"); v != "" {
			fmt.Fprintf(&extra, " content-range=%q", v)
		}
		if v := req.Header.Get("Content-Type"); v != "" && req.Method == http.MethodPut {
			fmt.Fprintf(&extra, " content-type=%q", v)
		}
		fmt.Fprintf(w, "%s %s %s %d in=%d out=%d%s %s\n", stamp(), req.Method, req.URL.RequestURI(), rec.status,
			body.n, rec.bytes, extra.String(), time.Since(start).Round(time.Millisecond))
	})
}

type countingReader struct {
	r io.ReadCloser
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *countingReader) Close() error { return c.r.Close() }
