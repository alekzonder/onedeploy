// Package client calls the HTTP API of the master.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/alekzonder/onedeploy/internal/version"
)

// Client calls one master with one token. It has no timeout of its own and
// does not retry: the caller's context rules.
type Client struct {
	base  string // the server URL without a trailing slash
	token string
	http  *http.Client

	mu      sync.Mutex
	headers map[string]string // sent with every call
}

// SetHeader sends the header with every later call; an empty value stops
// sending it. The agent sends its session this way.
func (c *Client) SetHeader(name, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.headers == nil {
		c.headers = map[string]string{}
	}
	if value == "" {
		delete(c.headers, name)
		return
	}
	c.headers[name] = value
}

// Error is an answer of the master that is not a success.
type Error struct {
	Location string // relative location of a fresh plan on conflict
	Status   int    // the HTTP status
	Message  string // the master's message
	Reason   string // the master's reason (api.Error.Reason); empty when none
	Body     []byte // the whole answer, for fields beyond the message
}

func (e *Error) Error() string { return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status) }

// New returns a client of the master at server, a base URL such as
// http://127.0.0.1:8443 or https://deploy.example.org:8443. caFile, when
// not empty, is a PEM file of a CA trusted in addition to the system's; it
// is only for https.
func New(server, token, caFile string) (*Client, error) {
	u, err := url.Parse(server)
	if err != nil {
		return nil, fmt.Errorf("server %q: %w", server, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("server %q: must be an http or https URL", server)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("server %q: the host is missing", server)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		if u.Scheme != "https" {
			return nil, fmt.Errorf("server %q: a CA file is only for https", server)
		}
		pool, err := caPool(caFile)
		if err != nil {
			return nil, err
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &Client{base: strings.TrimRight(server, "/"), token: token, http: &http.Client{Transport: tr}}, nil
}

func caPool(caFile string) (*x509.CertPool, error) {
	data, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read the CA file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("the CA file %s holds no PEM certificate", caFile)
	}
	return pool, nil
}

// Do calls the API: path is the whole path, such as /api/v1/agent/hello,
// with its query. in, when not nil, is sent as JSON; out, when not nil,
// receives the JSON answer. An answer without a body (204) leaves out as
// it is; an out of type *[]byte receives the answer as it is, undecoded,
// and one of type *Answer also the headers of the answer.
// An answer that is not 2xx is an *Error.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	contentType := ""
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("%s %s: encode the request: %w", method, path, err)
		}
		body, contentType = bytes.NewReader(data), "application/json"
	}
	return c.Send(ctx, method, path, contentType, body, out)
}

// Send is Do with a body sent as is, with the given content type (for
// example a release document, application/yaml).
func (c *Client) Send(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "onedeploy/"+version.String())
	c.mu.Lock()
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.mu.Unlock()
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := answerError(resp.StatusCode, data)
		e.Location = resp.Header.Get("Location")
		return e
	}
	switch raw := out.(type) {
	case *[]byte:
		*raw = data
		return nil
	case *Answer:
		raw.Body, raw.Header = data, resp.Header
		return nil
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decode the answer: %w", method, path, err)
	}
	return nil
}

// Answer is an answer as it is, undecoded, with its headers.
type Answer struct {
	Body   []byte
	Header http.Header
}

// answerError turns a non-2xx answer into an *Error with the master's
// message, or the status text when the answer is not the master's JSON.
func answerError(status int, data []byte) *Error {
	e := &Error{Status: status, Body: data}
	var body struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(data, &body); err == nil && body.Error != "" {
		e.Message, e.Reason = body.Error, body.Reason
		return e
	}
	e.Message = http.StatusText(status)
	if text := strings.TrimSpace(string(data)); text != "" && len(text) <= 200 {
		e.Message += ": " + text
	}
	return e
}

// IsStatus reports whether err is an *Error with the status.
func IsStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}
