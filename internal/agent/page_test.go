package agent

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/configfile"
	"github.com/alekzonder/onedeploy/internal/secrets"
)

// TestConfigurationPageHasEveryKey: every key of agent.yaml, found by the
// yaml tags of the raw configuration, is a row of the agent.yaml table of
// docs/configuration.md.
func TestConfigurationPageHasEveryKey(t *testing.T) {
	data, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	_, page, found := strings.Cut(string(data), "\n## agent.yaml")
	if !found {
		t.Fatal("docs/configuration.md has no section agent.yaml")
	}
	keys := slices.DeleteFunc(configfile.Keys(rawConfig{}), func(k string) bool { return k == "secrets.params" })
	for _, k := range configfile.Keys(secrets.OpenBaoParams{}) {
		keys = append(keys, "secrets.params."+k)
	}
	for _, k := range keys {
		if !strings.Contains(page, "| `"+k+"` |") {
			t.Errorf("docs/configuration.md: the table of agent.yaml has no row of the key %s", k)
		}
	}
	t.Logf("%d keys", len(keys))
}
