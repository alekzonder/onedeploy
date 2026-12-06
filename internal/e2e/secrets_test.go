package e2e

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"testing"

	"github.com/alekzonder/onedeploy/internal/api"
	"github.com/alekzonder/onedeploy/internal/secrets/baotest"
	"github.com/alekzonder/onedeploy/internal/testmods"
)

// secretValue is a random value no other text of the test can hold.
func secretValue(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "e2e-secret-" + hex.EncodeToString(b)
}

// secretReleaseDoc is a release of shop with web, which reads the secret
// db_password, in testing only.
func secretReleaseDoc(n int) string {
	return fmt.Sprintf(`format: 1
product: shop
revision: %s
subject: "release %d"
created: 2026-12-03T10:00:00Z
spec:
  product: shop
  services:
    web:
      module: fake
      artifact: { ref: shop/web }
      secrets: [db_password]
      environments:
        testing: {}
artifacts:
  shop/web: { version: "%d" }
`, commit(n), n, n)
}

// TestE2ESecrets: a service with a secret from a fake OpenBao is planned
// with the version resolved, released with the value in its file, and
// synced; every new version of the secret makes automation plan and apply
// testing by itself, and the agent keeps the files of the versions of the
// last two releases, as docs/secrets.md says. No value appears in a log,
// an answer of the API, a state, the master's database, the agent's own
// files or a notification.
func TestE2ESecrets(t *testing.T) {
	// The agent's token reads values; the master's reads metadata only.
	const token, masterToken = "s.e2e-openbao-agent", "s.e2e-openbao-master"
	bao, ts := baotest.Start(t, token)
	bao.SetMetadataToken(masterToken)
	const path = "onedeploy/shop/testing/web/db_password"
	values := []string{secretValue(t), secretValue(t), secretValue(t)}
	bao.Put(path, 1, baotest.Version{Fields: map[string]any{"value": values[0]}})

	side := t.TempDir()
	tokenFile := filepath.Join(side, "openbao.token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	masterTokenFile := filepath.Join(side, "openbao-master.token")
	if err := os.WriteFile(masterTokenFile, []byte(masterToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	notifyDir := filepath.Join(side, "onenotify")
	t.Setenv("FAKE_ONENOTIFY_DIR", notifyDir)
	// debug: the master also logs every request, so the search for the
	// values below covers as much as it can.
	w := newMasterYAML(t, "debug", "    environments:\n      testing: { deploy: auto }\n", fmt.Sprintf(`secrets:
  provider: openbao
  interval: 1s
  params:
    addr: %s
    token_file: %s
notify:
  enabled: true
  command: %s
`, ts.URL, masterTokenFile, filepath.Join(testmods.FakeOnenotify(), "onenotify")), agentTimeout)
	w.agentExtra = fmt.Sprintf("secrets:\n  provider: openbao\n  params:\n    addr: %s\n    token_file: %s\n", ts.URL, tokenFile)
	w.startAgent("t", "shop/testing")
	w.waitFor("agent t online", func() bool { return w.listAgents()["t"].Online })

	// Release 1: the plan resolves version 1, the file holds the value.
	mustContain(t, "push 1", w.push(secretReleaseDoc(1)), "release 1 of shop accepted")
	w.waitSynced("testing", "release 1")
	var plan *api.Plan
	for _, p := range w.plansOf("testing") {
		if p.Source == "release 1" && p.Auto {
			plan = &p
			break
		}
	}
	if plan == nil || plan.Status != "applied" || plan.Target.Services["web"].Secrets["db_password"] != 1 {
		t.Fatalf("the plan of release 1: %+v", plan)
	}
	secretsDir := filepath.Join(w.dir, "agents", "t", "state", "services", "shop", "testing", "web.secrets", "db_password")
	versionFiles := func() string {
		entries, err := os.ReadDir(secretsDir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return strings.Join(names, ",")
	}
	checkFile := func(version int) {
		t.Helper()
		checkSecretFile(t, filepath.Join(secretsDir, fmt.Sprint(version)), values[version-1])
	}
	checkFile(1)
	if got := versionFiles(); got != "1" {
		t.Errorf("version files after release 1: %s", got)
	}

	// Versions 2 and 3: the secrets tick plans and applies each by itself;
	// after a release the files of its versions and of the release before
	// it are kept, the others removed.
	for version := 2; version <= 3; version++ {
		deployments := len(w.deploymentsOf("testing"))
		if n := bao.Write(path, map[string]any{"value": values[version-1]}); n != version {
			t.Fatalf("the fake wrote version %d, want %d", n, version)
		}
		w.waitFor(fmt.Sprintf("version %d applied by automation", version), func() bool {
			return strings.Contains(w.ok("state", "get", "shop", "testing"), fmt.Sprintf("db_password: %d", version))
		})
		w.waitSynced("testing", "release 1")
		list := w.deploymentsOf("testing")
		if len(list) != deployments+1 || list[0].By != "automation" || list[0].Status != "applied" {
			t.Errorf("deployments after version %d: %d (were %d), newest %+v", version, len(list), deployments, list[0].Deployment)
		}
		checkFile(version)
		want := fmt.Sprintf("%d,%d", version-1, version)
		w.waitFor(fmt.Sprintf("the version files %s", want), func() bool { return versionFiles() == want })
	}

	w.secretsComeBack(bao, masterToken, notifyDir)

	calls, err := testmods.OnenotifyCalls(notifyDir)
	if err != nil {
		t.Fatal(err)
	}
	var notes strings.Builder
	for _, c := range calls {
		notes.WriteString(strings.Join(c.Args, "\n") + "\n" + c.Stdin + "\n")
	}
	mustContain(t, "the notifications", notes.String(), "--title=APPLIED shop/testing", "secrets: db_password 1 -> 2",
		"secrets: db_password 2 -> 3")

	// No value anywhere but in its file.
	texts := w.secretTexts(notes.String())
	checkTokens(t, bao, token, masterToken)
	for what, text := range texts {
		for i, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("%s holds the value of version %d", what, i+1)
			}
		}
	}
	if len(texts) < 15 {
		t.Errorf("only %d texts searched", len(texts))
	}
}

// planFailedNotes counts the notifications PLAN FAILED shop/testing.
func planFailedNotes(t *testing.T, notifyDir string) int {
	t.Helper()
	calls, err := testmods.OnenotifyCalls(notifyDir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range calls {
		if slices.Contains(c.Args, "--title=PLAN FAILED shop/testing") {
			n++
		}
	}
	return n
}

// waitFailedPlan waits for a failed plan of automation of the source on
// testing.
func (w *world) waitFailedPlan(source string) {
	w.t.Helper()
	w.waitFor("a failed plan of "+source, func() bool {
		return slices.ContainsFunc(w.plansOf("testing"), func(p api.Plan) bool {
			return p.Source == source && p.Auto && p.Status == "failed"
		})
	})
}

// secretsComeBack: release 2 arrives while the provider refuses the
// master (its plan fails, told once); when the provider answers again,
// automation builds it again and applies it. Release 3 names api_key,
// which does not exist (its plan fails, told once); once api_key is
// written, automation applies it. No second notification of a target.
func (w *world) secretsComeBack(bao *baotest.Server, masterToken, notifyDir string) {
	t := w.t
	failedBefore := planFailedNotes(t, notifyDir)
	bao.SetMetadataToken("s.e2e-refused")
	from := len(w.master.log.String())
	mustContain(t, "push 2", w.push(secretReleaseDoc(2)), "release 2 of shop accepted")
	w.waitFailedPlan("release 2")
	w.waitFor("the secrets check to see the provider fail", func() bool {
		return strings.Contains(w.master.log.String()[from:], `msg="secrets check: the secrets provider did not answer"`)
	})
	bao.SetMetadataToken(masterToken)
	w.waitSynced("testing", "release 2")
	if d := w.waitDeployment("testing", "release 2"); d.By != "automation" || d.Status != "applied" {
		t.Errorf("release 2: by %s, %s", d.By, d.Status)
	}
	if n := planFailedNotes(t, notifyDir) - failedBefore; n != 1 {
		t.Errorf("release 2 was told failed %d times", n)
	}

	doc := strings.Replace(secretReleaseDoc(3), "secrets: [db_password]", "secrets: [db_password, api_key]", 1)
	mustContain(t, "push 3", w.push(doc), "release 3 of shop accepted")
	w.waitFailedPlan("release 3")
	bao.Write("onedeploy/shop/testing/web/api_key", map[string]any{"value": secretValue(t)})
	w.waitSynced("testing", "release 3")
	if n := planFailedNotes(t, notifyDir) - failedBefore; n != 2 {
		t.Errorf("%d notifications of failed plans for releases 2 and 3, want 2", n)
	}
}

// secretTexts is every text a value of a secret must not be in: the logs
// of the master and of agent t, the notifications, the answers of the API
// about shop/testing, and the files of the master and of the agents but
// the secret files.
func (w *world) secretTexts(notes string) map[string]string {
	w.t.Helper()
	texts := map[string]string{
		"the master's log":     w.master.log.String(),
		"the agent's log":      w.agents["t"].log.String(),
		"the notifications":    notes,
		"state get":            w.ok("state", "get", "shop", "testing"),
		"history":              w.ok("history", "shop", "testing", "-o", "json"),
		"status":               w.ok("status", "shop", "testing", "-o", "json"),
		"plans":                w.ok("plans", "shop", "testing", "-o", "json"),
		"deployments":          w.ok("deployments", "shop", "testing", "-o", "json"),
		"audit":                w.ok("audit", "-o", "json"),
		"agents":               w.ok("agents", "-o", "json"),
		"agent history":        w.ok("agent", "history", "-c", w.agentConfig("t")),
		"the release (latest)": w.ok("release", "show", "shop", "latest"),
	}
	for _, d := range w.deploymentsOf("testing") {
		texts[fmt.Sprintf("logs %d", d.ID)] = w.ok("logs", fmt.Sprint(d.ID))
	}
	// The files of the master and of the agent, but for the secret files.
	for _, root := range []string{filepath.Join(w.dir, "master"), filepath.Join(w.dir, "agents")} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if strings.Contains(p, ".secrets"+string(filepath.Separator)) {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			texts[p] = string(data)
			return nil
		})
		if err != nil {
			w.t.Fatal(err)
		}
	}
	return texts
}

// checkSecretFile checks that the file of a secret's version is 0444 and
// holds the value; the value itself is never printed.
func checkSecretFile(t *testing.T, file, value string) {
	t.Helper()
	fi, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o444 || string(data) != value {
		t.Errorf("%s: mode %v, holds the value: %v", file, fi.Mode().Perm(), string(data) == value)
	}
}

// checkTokens checks that every read of a value carried the agent's token
// and that the master's token was used, for metadata only.
func checkTokens(t *testing.T, bao *baotest.Server, agent, master string) {
	t.Helper()
	requests, tokens := bao.Requests(), bao.Tokens()
	var dataReads, masterReads int
	for i, req := range requests {
		isData := strings.HasPrefix(req, "GET /v1/kv/data/")
		switch {
		case isData && tokens[i] != agent:
			t.Errorf("%s carried a token other than the agent's (the master's: %v)", req, tokens[i] == master)
		case isData:
			dataReads++
		case tokens[i] == master && !strings.HasPrefix(req, "GET /v1/kv/metadata/"):
			t.Errorf("%s carried the master's token", req)
		case tokens[i] == master:
			masterReads++
		}
	}
	if dataReads == 0 || masterReads == 0 {
		t.Errorf("reads of values %d, of metadata with the master's token %d", dataReads, masterReads)
	}
}
