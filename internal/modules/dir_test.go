package modules

import "testing"

func TestDefaultDir(t *testing.T) {
	none := func(string) string { return "" }
	home := func() (string, error) { return "/home/u", nil }
	if got := dirFor("linux", none, home); got != "/usr/lib/onedeploy/modules" {
		t.Errorf("linux: %s", got)
	}
	if got := dirFor("darwin", none, home); got != "/home/u/.local/lib/onedeploy/modules" {
		t.Errorf("darwin: %s", got)
	}
	env := func(k string) string {
		if k == "ONEDEPLOY_MODULES" {
			return "/opt/mods"
		}
		return ""
	}
	for _, goos := range []string{"linux", "darwin"} {
		if got := dirFor(goos, env, home); got != "/opt/mods" {
			t.Errorf("%s with the variable: %s", goos, got)
		}
	}
	t.Setenv("ONEDEPLOY_MODULES", "/x/mods")
	if DefaultDir() != "/x/mods" {
		t.Errorf("DefaultDir = %s", DefaultDir())
	}
}
