package secrets

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultTimeout bounds one call to the provider when OpenBao.Timeout is 0.
const DefaultTimeout = 10 * time.Second

// DefaultMount is the mount of the KV version 2 engine when the params
// name none.
const DefaultMount = "kv"

// maxAnswer bounds the answer the provider may send to one call.
const maxAnswer = 1 << 20

// OpenBao is a provider over the KV version 2 engine of OpenBao (or Vault)
// mounted at Mount. The master calls only Latest and Usable, which read
// <Addr>/v1/<Mount>/metadata/<path>; the agent calls only Read, which
// reads <Addr>/v1/<Mount>/data/<path>?version=<n>. The token is sent as
// X-Vault-Token and never appears in an error; redirects are not followed,
// so that it is never sent elsewhere.
type OpenBao struct {
	Addr   string // https://host:port, without a trailing slash
	Token  string // read from the token file; never logged
	Mount  string
	CAFile string
	HTTP   *http.Client
	// Timeout bounds one call; DefaultTimeout when 0.
	Timeout time.Duration

	tokenFile string
	mu        sync.Mutex // guards Token and HTTP
}

// OpenBaoParams are the params of the provider openbao; the yaml tags
// name their keys (the configuration page's test reads them).
type OpenBaoParams struct {
	Addr      string `yaml:"addr"`       // the URL of OpenBao, http or https
	TokenFile string `yaml:"token_file"` // the file holding the token
	Mount     string `yaml:"mount"`      // the mount of the KV v2 engine, default kv
	CAFile    string `yaml:"ca_file"`    // a CA OpenBao's certificate is signed by, for https
}

// ParseOpenBaoParams reads and checks the params of the provider: every
// value a string, no key but addr, token_file, mount and ca_file, addr an
// http or https URL, token_file given. No file is read.
func ParseOpenBaoParams(params map[string]any) (OpenBaoParams, error) {
	var p OpenBaoParams
	fields := map[string]*string{"addr": &p.Addr, "token_file": &p.TokenFile, "mount": &p.Mount, "ca_file": &p.CAFile}
	for _, k := range slices.Sorted(maps.Keys(params)) {
		to, ok := fields[k]
		if !ok {
			return p, fmt.Errorf("unknown key %q", k)
		}
		s, ok := params[k].(string)
		if !ok && params[k] != nil {
			return p, fmt.Errorf("%s must be a string", k)
		}
		*to = s
	}
	if p.Addr == "" {
		return p, errors.New("addr is required")
	}
	u, err := url.Parse(p.Addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return p, fmt.Errorf("addr %q: must be an http or https URL such as https://openbao.example.org:8200", p.Addr)
	}
	p.Addr = strings.TrimRight(p.Addr, "/")
	if p.TokenFile == "" {
		return p, errors.New("token_file is required")
	}
	if p.Mount == "" {
		p.Mount = DefaultMount
	}
	if err := checkSegments(p.Mount); err != nil {
		return p, fmt.Errorf("mount %q: %w", p.Mount, err)
	}
	if p.CAFile != "" && u.Scheme != "https" {
		return p, fmt.Errorf("ca_file is only for https, addr is %s", p.Addr)
	}
	return p, nil
}

// NewOpenBao makes a provider of the params (see ParseOpenBaoParams) and
// reads its token. Relative paths in the params must have been resolved.
func NewOpenBao(params map[string]any) (*OpenBao, error) {
	p, err := ParseOpenBaoParams(params)
	if err != nil {
		return nil, err
	}
	tok, err := ReadToken(p.TokenFile)
	if err != nil {
		return nil, err
	}
	var pool *x509.CertPool
	if p.CAFile != "" {
		if pool, err = caPool(p.CAFile); err != nil {
			return nil, err
		}
	}
	return &OpenBao{
		Addr: p.Addr, Token: tok, Mount: p.Mount, CAFile: p.CAFile, tokenFile: p.TokenFile,
		HTTP: newHTTPClient(pool),
	}, nil
}

// newHTTPClient is the client of the provider: the environment's proxy
// settings like any HTTP client of the process, the CA pool when not nil,
// and no redirect followed, so that the token is never sent elsewhere.
func newHTTPClient(pool *x509.CertPool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if pool != nil {
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// String names the provider without its token.
func (o *OpenBao) String() string { return fmt.Sprintf("openbao %s, mount %s", o.Addr, o.Mount) }

// ReadToken reads a token file: a regular file holding one non-empty line.
// Errors name the file, never the content.
func ReadToken(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("token_file %s: not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token_file: %w", err)
	}
	tok := strings.TrimSpace(string(data))
	switch {
	case tok == "":
		return "", fmt.Errorf("token_file %s is empty", path)
	case strings.ContainsAny(tok, "\r\n"):
		return "", fmt.Errorf("token_file %s must hold the token on one line", path)
	}
	return tok, nil
}

func caPool(caFile string) (*x509.CertPool, error) {
	data, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("ca_file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("ca_file %s holds no PEM certificate", caFile)
	}
	return pool, nil
}

// versionMeta is one version in the metadata of an entry.
type versionMeta struct {
	DeletionTime string `json:"deletion_time"`
	Destroyed    bool   `json:"destroyed"`
}

func (v versionMeta) usable() bool { return !v.Destroyed && v.DeletionTime == "" }

// versions reads the metadata of an entry: its versions by number.
func (o *OpenBao) versions(ctx context.Context, path string) (map[string]versionMeta, error) {
	body, err := o.get(ctx, "metadata", path, 0)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Data struct {
			Versions map[string]versionMeta `json:"versions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("the metadata of %s: %w", path, err)
	}
	return doc.Data.Versions, nil
}

// Latest is the newest version of the secret that is neither deleted nor
// destroyed.
func (o *OpenBao) Latest(ctx context.Context, path string) (int, error) {
	vs, err := o.versions(ctx, path)
	if err != nil {
		return 0, err
	}
	latest := 0
	for k, v := range vs {
		n, err := strconv.Atoi(k)
		if err == nil && n > latest && v.usable() {
			latest = n
		}
	}
	if latest == 0 {
		return 0, fmt.Errorf("%s has no version that is neither deleted nor destroyed: %w", path, ErrNotFound)
	}
	return latest, nil
}

// Usable reports whether the version is neither deleted nor destroyed;
// ErrVersionNotFound when the secret has no such version.
func (o *OpenBao) Usable(ctx context.Context, path string, version int) (bool, error) {
	vs, err := o.versions(ctx, path)
	if err != nil {
		return false, err
	}
	v, ok := vs[strconv.Itoa(version)]
	if !ok {
		return false, fmt.Errorf("%s version %d: %w", path, version, ErrVersionNotFound)
	}
	return v.usable(), nil
}

// Read returns the value of the version: the field "value" of the entry,
// else the field "b64" decoded from base64. Errors never carry the
// content of the entry.
func (o *OpenBao) Read(ctx context.Context, path string, version int) ([]byte, error) {
	if version < 1 {
		return nil, fmt.Errorf("%s: version %d must be 1 or more", path, version)
	}
	body, err := o.get(ctx, "data", path, version)
	if err != nil {
		return nil, err
	}
	where := fmt.Sprintf("%s version %d", path, version)
	var doc struct {
		Data *struct {
			Data map[string]json.RawMessage `json:"data"`
		} `json:"data"`
	}
	// The decoding error is not shown: it could quote the content.
	if json.Unmarshal(body, &doc) != nil {
		return nil, fmt.Errorf("%s: the answer is not the JSON of a KV version 2 entry", where)
	}
	if doc.Data == nil || doc.Data.Data == nil {
		return nil, fmt.Errorf("%s is deleted or destroyed: %w", where, ErrNotFound)
	}
	fields := doc.Data.Data
	var s string
	if raw, ok := fields["value"]; ok {
		if json.Unmarshal(raw, &s) != nil {
			return nil, fmt.Errorf(`%s: the field "value" is not a string`, where)
		}
		return []byte(s), nil
	}
	if raw, ok := fields["b64"]; ok {
		if json.Unmarshal(raw, &s) != nil {
			return nil, fmt.Errorf(`%s: the field "b64" is not a string`, where)
		}
		v, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf(`%s: the field "b64" is not base64`, where)
		}
		return v, nil
	}
	return nil, fmt.Errorf(`%s: the entry has neither a "value" nor a "b64" field`, where)
}

// get reads <Addr>/v1/<Mount>/<kind>/<path>, with ?version=<version> when
// version > 0, within the timeout. A 404 is ErrNotFound. A 403 reads the
// token file again and, when the token changed (it was rotated), tries
// once more.
func (o *OpenBao) get(ctx context.Context, kind, path string, version int) ([]byte, error) {
	if err := checkSegments(path); err != nil {
		return nil, fmt.Errorf("path %q: %w", path, err)
	}
	u := o.Addr + "/v1/" + escape(o.Mount) + "/" + kind + "/" + escape(path)
	if version > 0 {
		u += "?version=" + strconv.Itoa(version)
	}
	o.mu.Lock()
	tok := o.Token
	o.mu.Unlock()
	status, body, err := o.call(ctx, u, tok)
	if err == nil && status == http.StatusForbidden && o.tokenFile != "" {
		if fresh, rerr := ReadToken(o.tokenFile); rerr == nil && fresh != tok {
			o.mu.Lock()
			o.Token = fresh
			o.mu.Unlock()
			status, body, err = o.call(ctx, u, fresh)
		}
	}
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusNotFound:
		return nil, fmt.Errorf("%s: %w", path, ErrNotFound)
	case status != http.StatusOK:
		return nil, fmt.Errorf("GET %s: %d %s%s", u, status, http.StatusText(status), providerErrors(body))
	}
	return body, nil
}

// call makes one GET with the token. Its errors are those of the HTTP
// client, which name the URL and never the headers.
func (o *OpenBao) call(ctx context.Context, u, token string) (int, []byte, error) {
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("GET %s: %w", u, err)
	}
	req.Header.Set("X-Vault-Token", token)
	resp, err := o.client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return 0, nil, fmt.Errorf("GET %s: read the answer: %w", u, err)
	}
	if len(body) > maxAnswer {
		return 0, nil, fmt.Errorf("GET %s: the answer is larger than %d bytes", u, maxAnswer)
	}
	return resp.StatusCode, body, nil
}

// client is HTTP; an OpenBao made without NewOpenBao gets the same client
// NewOpenBao makes (without a CA file), never one that follows redirects.
func (o *OpenBao) client() *http.Client {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.HTTP == nil {
		o.HTTP = newHTTPClient(nil)
	}
	return o.HTTP
}

// providerErrors is ": " and the "errors" of an error answer of OpenBao,
// one line, cut; "" when there are none.
func providerErrors(body []byte) string {
	var doc struct {
		Errors []string `json:"errors"`
	}
	if json.Unmarshal(body, &doc) != nil || len(doc.Errors) == 0 {
		return ""
	}
	s := strings.Join(doc.Errors, "; ")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + "…"
	}
	return ": " + s
}

// escape escapes every segment of a path for a URL.
func escape(path string) string {
	segs := strings.Split(path, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
