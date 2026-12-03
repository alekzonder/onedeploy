package names

import (
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	for _, ok := range []string{"crafter", "dev-2", "a_b", strings.Repeat("a", 40)} {
		if err := Check("service", ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Dev", "a.b", "-a", strings.Repeat("a", 41)} {
		if Check("service", bad) == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	err := Check("service", "a.b")
	want := `service name "a.b": must match ^[a-z0-9][a-z0-9_-]*$ and be at most 40 characters`
	if err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
}

func TestCheckSecret(t *testing.T) {
	if err := CheckSecret("db_password"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"DB", "1a", "a-b", ""} {
		if CheckSecret(bad) == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
