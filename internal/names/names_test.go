package names

import (
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	for _, ok := range []string{"crafter", "dev-2", "0a", strings.Repeat("a", 40)} {
		if err := Check("service", ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Dev", "a.b", "a_b", "-a", strings.Repeat("a", 41)} {
		if Check("service", bad) == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	err := Check("service", "a.b")
	want := `service name "a.b": must match ^[a-z0-9][a-z0-9-]*$ and be at most 40 characters`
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

// M9: an artifact ref or version is one word that cannot be read as a flag.
func TestCheckArtifact(t *testing.T) {
	for _, ok := range []string{"redis", "registry.example.com:5000/a/b", "1.37", "v1.2.3-rc.1"} {
		if err := CheckArtifact("artifact.ref", ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "--help", "-x", "a b", "1\n2", "a\tb", "x\x00", " 1"} {
		err := CheckArtifact("artifact.version", bad)
		if err == nil || !strings.HasPrefix(err.Error(), "artifact.version ") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
