package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/pkg/module"
)

// demoHome is $DEMO of Getting started in the examples of the docs.
const demoHome = "/home/me/onedeploy-demo"

func readDoc(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// demoRequest is the request release-1.json of Getting started.
func demoRequest(t *testing.T, doc string) module.Request {
	t.Helper()
	_, text, ok := strings.Cut(doc, "cat > release-1.json <<EOF\n")
	if !ok {
		t.Fatal("no release-1.json in getting-started.md")
	}
	text, _, _ = strings.Cut(text, "\nEOF\n")
	text = strings.NewReplacer("$DEMO", demoHome, `\$`, "$").Replace(text)
	var req module.Request
	if err := json.Unmarshal([]byte(text), &req); err != nil {
		t.Fatal(err)
	}
	return req
}

var (
	composeNameInDocsRe = regexp.MustCompile(`compose\.[0-9a-f]{12}\.yaml`)
	envNameInDocsRe     = regexp.MustCompile(`app\.[0-9a-f]{12}\.env`)
	hashInDocsRe        = regexp.MustCompile(`(?:"config_hash": "|config-hash: )([0-9a-f]{16})`)
)

// M7: the compose file, the file names and the hashes the docs show are
// those the module renders for the request of Getting started.
func TestDocsShowWhatTheModuleRenders(t *testing.T) {
	started := readDoc(t, "getting-started.md")
	req := demoRequest(t, started)
	p, err := decodeParams(req.Params)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := render(req, p)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := render(withVersion(req, "latest"), p)
	if err != nil {
		t.Fatal(err)
	}
	if want := releaseTimeout(p).Milliseconds(); !strings.Contains(started, "("+strconv.FormatInt(want, 10)+": ") {
		t.Errorf("getting-started.md: release_timeout_ms is %d", want)
	}
	docker := readDoc(t, "modules/docker.md")
	_, block, _ := strings.Cut(docker, "the compose file for the request of [Getting started]")
	_, block, _ = strings.Cut(block, "```yaml\n")
	block, _, _ = strings.Cut(block, "```")
	if block != r1.Compose {
		t.Errorf("modules/docker.md: the compose file is not what the module renders:\n%s", r1.Compose)
	}
	for _, name := range composeNameInDocsRe.FindAllString(started, -1) {
		if name != r1.ComposeFile && name != r2.ComposeFile {
			t.Errorf("getting-started.md: %s is neither %s nor %s", name, r1.ComposeFile, r2.ComposeFile)
		}
	}
	for _, name := range envNameInDocsRe.FindAllString(started+docker, -1) {
		if name != r1.EnvFile {
			t.Errorf("docs: %s is not %s", name, r1.EnvFile)
		}
	}
	for _, doc := range []string{"getting-started.md", "module-protocol.md", "modules/docker.md"} {
		for _, m := range hashInDocsRe.FindAllStringSubmatch(readDoc(t, doc), -1) {
			if m[1] != r1.Hash {
				t.Errorf("%s: config hash %s is not %s", doc, m[1], r1.Hash)
			}
		}
	}
}
