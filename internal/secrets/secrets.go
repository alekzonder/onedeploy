// Package secrets is the secrets provider: the master asks it which
// versions of a secret exist (metadata only, never a value), the agent
// reads the value of exactly the version its task names. Its one
// implementation is OpenBao's KV version 2.
//
// Values never appear in an error: errors name the path and the version of
// a secret, never its content, and never the provider's token.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrNotFound: the secret does not exist, or the version asked for is not
// there to read.
var ErrNotFound = errors.New("secret not found")

// ErrVersionNotFound: the secret exists but never had the version asked for
// (or the provider no longer keeps it).
var ErrVersionNotFound = errors.New("secret version not found")

// Meta is the master's side of a provider: what versions exist. It never
// returns a value.
type Meta interface {
	// Latest is the newest usable version (neither deleted nor destroyed);
	// ErrNotFound when the secret does not exist or has no usable version.
	Latest(ctx context.Context, path string) (int, error)
	// Usable reports whether the version is neither deleted nor destroyed;
	// ErrNotFound when the secret does not exist, ErrVersionNotFound when
	// it has no such version.
	Usable(ctx context.Context, path string, version int) (bool, error)
}

// Reader is the agent's side of a provider: the value of one version.
type Reader interface {
	// Read returns the value of the version: the field "value" of the
	// entry, or the field "b64" decoded from base64 when there is no
	// "value".
	Read(ctx context.Context, path string, version int) ([]byte, error)
}

// The providers there are.
const ProviderOpenBao = "openbao"

// CheckProvider fails for any provider but openbao.
func CheckProvider(name string) error {
	if name != ProviderOpenBao {
		return fmt.Errorf("unknown provider; the only one is %s", ProviderOpenBao)
	}
	return nil
}

// metaOnly hides every method of a provider but those of Meta.
type metaOnly struct{ m Meta }

func (o metaOnly) Latest(ctx context.Context, path string) (int, error) { return o.m.Latest(ctx, path) }

func (o metaOnly) Usable(ctx context.Context, path string, version int) (bool, error) {
	return o.m.Usable(ctx, path, version)
}

// MetaOnly is the provider as the master holds it: a Meta that cannot be
// turned into a Reader by a type assertion.
func MetaOnly(m Meta) Meta { return metaOnly{m: m} }

// DefaultPath is the template of a secret's path when the master's
// configuration names none.
const DefaultPath = "onedeploy/{product}/{environment}/{service}/{name}"

// Path fills a template: {product}, {environment}, {service} and {name}
// are replaced by the names (which the naming rules keep free of "/", "."
// at the start and "{").
func Path(template, product, environment, service, name string) string {
	return strings.NewReplacer("{product}", product, "{environment}", environment,
		"{service}", service, "{name}", name).Replace(template)
}

// CheckPath checks a template: relative, made of non-empty segments other
// than "." and "..", with no placeholder but the four, and with {name}, so
// that every secret of a service has a path of its own.
func CheckPath(template string) error {
	filled := Path(template, "p", "e", "s", "n")
	switch {
	case template == "":
		return errors.New("must not be empty")
	case !strings.Contains(template, "{name}"):
		return fmt.Errorf("%q must contain {name}", template)
	case strings.ContainsAny(filled, "{}"):
		return fmt.Errorf("%q: the placeholders are {product}, {environment}, {service} and {name}", template)
	}
	if err := checkSegments(filled); err != nil {
		return fmt.Errorf("%q: %w", template, err)
	}
	return nil
}

// checkSegments refuses an absolute path, an empty segment, ".", "..", and
// a character a URL path would read otherwise ("?", "#", "%", "\").
func checkSegments(path string) error {
	if strings.ContainsAny(path, "?#%\\") || strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New(`must not contain "?", "#", "%", "\" or control characters`)
	}
	for _, seg := range strings.Split(path, "/") {
		switch seg {
		case "":
			return errors.New("must be relative, without empty segments")
		case ".", "..":
			return errors.New(`must not contain "." or ".." segments`)
		}
	}
	return nil
}
