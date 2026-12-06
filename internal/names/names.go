// Package names holds the naming rules of products, environments, services, modules, slots and secrets.
package names

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const maxLen = 40

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	secretRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Check validates the name of a product, an environment, a service, a
// module or a slot; kind ("product", "environment", "service", "module",
// "slot") is used in the error text.
func Check(kind, value string) error {
	if len(value) > maxLen || !nameRe.MatchString(value) {
		return fmt.Errorf("%s name %q: must match %s and be at most %d characters", kind, value, nameRe, maxLen)
	}
	return nil
}

// CheckSecret validates the name of a secret.
func CheckSecret(value string) error {
	if !secretRe.MatchString(value) {
		return fmt.Errorf("secret name %q: must match %s", value, secretRe)
	}
	return nil
}

// CheckArtifact validates an artifact ref or version; field ("artifact.ref",
// "artifact.version") is used in the error text. The value must not be
// empty, must not contain whitespace or control characters, and must not
// begin with "-", which a command would read as a flag.
func CheckArtifact(field, value string) error {
	switch {
	case value == "":
		return fmt.Errorf("%s must not be empty", field)
	case strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return fmt.Errorf("%s %q must not contain whitespace or control characters", field, value)
	case strings.HasPrefix(value, "-"):
		return fmt.Errorf("%s %q must not begin with \"-\"", field, value)
	}
	return nil
}
