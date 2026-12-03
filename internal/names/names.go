// Package names holds the naming rules of products, environments, services, modules and secrets.
package names

import (
	"fmt"
	"regexp"
)

const maxLen = 40

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	secretRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Check validates the name of a product, an environment, a service or a
// module; kind ("product", "environment", "service", "module") is used in
// the error text.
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
