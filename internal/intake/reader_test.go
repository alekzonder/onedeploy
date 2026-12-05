package intake

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/registry"
	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
)

// Repositories of the fake registry of the reader tests.
const (
	descRepo = "crafter/deploy-config"
	apiRepo  = "crafter/api"
	webRepo  = "crafter/web"
)

// fixture is a fake registry holding the product crafter: its Name is
// crafter/api, so that PutManifest and PutBlob write the api image.
type fixture struct {
	t              *testing.T
	reg            *rt.Registry
	desc, api, web string // the refs
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	reg := rt.New(t, apiRepo)
	return &fixture{t: t, reg: reg, desc: reg.RefOf(descRepo), api: reg.RefOf(apiRepo), web: reg.RefOf(webRepo)}
}

// specOf is a product file of crafter whose services follow the refs, each
// in the environment testing.
func specOf(product string, refs ...string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "product: %s\ndefaults: {module: docker}\nservices:\n", product)
	for i, ref := range refs {
		fmt.Fprintf(&b, "  svc%d: {artifact: {ref: %s}, environments: {testing: {}}}\n", i, ref)
	}
	return []byte(b.String())
}

// labels are the labels of version v and the extra pairs (key, value, ...).
func labels(v string, extra ...string) map[string]string {
	m := map[string]string{}
	if v != "" {
		m[LabelVersion] = v
	}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	return m
}

// push stores an image in repo under latest and, when the version label is
// set and a valid tag, under the version; it returns the digest.
func (f *fixture) push(repo string, l map[string]string, files ...rt.File) string {
	d := f.reg.PushLabelled(repo, Tag, l, files...)
	if v := l[LabelVersion]; registry.ValidTag(v) {
		f.reg.TagAs(repo, v, d)
	}
	return d
}

// pushDescription pushes the description of version v holding the file.
func (f *fixture) pushDescription(v string, file []byte) string {
	return f.push(descRepo, labels(v), rt.File{Name: DescriptionFile, Body: file})
}

// ready pushes the ready set of TestReadReadySet.
func (f *fixture) ready() {
	f.pushDescription("4", specOf("crafter", f.api, f.web))
	f.push(apiRepo, labels("15", LabelRevision, "a1b2c3d", LabelModified, "true"))
	f.push(webRepo, labels("32"))
}

func (f *fixture) source() Source { return Source{Product: "crafter", Description: f.desc} }

func (f *fixture) read(r *Reader) *Set {
	f.t.Helper()
	set, err := r.Read(context.Background())
	if err != nil {
		f.t.Fatalf("Read: %v", err)
	}
	return set
}

func wantState(t *testing.T, set *Set, state, reason string) {
	t.Helper()
	if set.State != state || set.Reason != reason {
		t.Errorf("set = %s %q,\nwant %s %q", set.State, set.Reason, state, reason)
	}
}

func TestReadReadySet(t *testing.T) {
	f := newFixture(t)
	f.ready()
	set := f.read(NewReader(f.source()))
	wantState(t, set, SetReady, "")
	if want := "description=4\n" + f.api + "=15\n" + f.web + "=32"; set.Key() != want {
		t.Errorf("Key = %q, want %q", set.Key(), want)
	}
	if set.Product != "crafter" || set.Spec == nil || set.Spec.Product != "crafter" {
		t.Errorf("product %q spec %+v", set.Product, set.Spec)
	}
	if set.Description != (Image{Ref: f.desc, Version: "4"}) {
		t.Errorf("description = %+v", set.Description)
	}
	want := []Image{{Ref: f.api, Version: "15", Revision: "a1b2c3d", Modified: true}, {Ref: f.web, Version: "32"}}
	if len(set.Images) != 2 || set.Images[0] != want[0] || set.Images[1] != want[1] {
		t.Errorf("images = %+v, want %+v", set.Images, want)
	}
}

func TestReadWaitsForTheDescription(t *testing.T) {
	f := newFixture(t)
	f.push(apiRepo, labels("15"))
	set := f.read(NewReader(f.source()))
	wantState(t, set, SetWaiting, f.desc+":latest does not exist")
	if set.Spec != nil || len(set.Images) != 0 || set.Description.Ref != f.desc || set.Key() != "description=" {
		t.Errorf("set = %+v", set)
	}
}

func TestReadWaitsForAnImage(t *testing.T) {
	f := newFixture(t)
	f.pushDescription("4", specOf("crafter", f.api, f.web))
	f.push(apiRepo, labels("15"))
	set := f.read(NewReader(f.source()))
	wantState(t, set, SetWaiting, f.web+":latest does not exist")
	if len(set.Images) != 2 || set.Images[0].Version != "15" || set.Images[1] != (Image{Ref: f.web}) {
		t.Errorf("images = %+v", set.Images)
	}
}

func TestReadWaitsForTheVersionTag(t *testing.T) {
	f := newFixture(t)
	f.pushDescription("4", specOf("crafter", f.api))
	d := f.reg.PushLabelled(apiRepo, Tag, labels("15"))
	r := NewReader(f.source())
	set := f.read(r)
	wantState(t, set, SetWaiting, f.api+":15 does not exist (latest is version 15)")
	if set.Images[0].Version != "15" {
		t.Errorf("images = %+v", set.Images)
	}
	f.reg.TagAs(apiRepo, "15", d)
	wantState(t, f.read(r), SetReady, "")
}

func TestReadUnusable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture) // pushes everything but what is named
		want  func(f *fixture) string
	}{
		{"no version label", func(f *fixture) {
			f.pushDescription("4", specOf("crafter", f.api))
			f.push(apiRepo, labels("", LabelRevision, "a1b2c3d"))
		}, func(f *fixture) string { return f.api + ":latest has no label org.opencontainers.image.version" }},
		{"version not a tag", func(f *fixture) {
			f.pushDescription("4", specOf("crafter", f.api))
			f.push(apiRepo, labels("1 2"))
		}, func(f *fixture) string { return f.api + `:latest: version "1 2" is not a valid tag` }},
		{"version tag of another image", func(f *fixture) {
			f.pushDescription("4", specOf("crafter", f.api))
			f.reg.PushLabelled(apiRepo, "15", labels("14"))
			f.reg.PushLabelled(apiRepo, Tag, labels("15"))
		}, func(f *fixture) string { return f.api + ":15 is not the image of " + f.api + ":latest" }},
		{"labels cannot be read", func(f *fixture) {
			f.pushDescription("4", specOf("crafter", f.api))
			cfg := f.reg.Blob(rt.OCIConfig, []byte("not json"))
			f.reg.PutManifest(Tag, rt.OCIManifest, rt.ImageManifest(cfg, f.reg.Blob(rt.OCILayerGz, rt.Gzip(rt.Tar()))))
		}, func(f *fixture) string {
			d, _ := registry.New(f.api, "", "", "")
			digest, _ := d.Digest(context.Background(), Tag)
			return f.api + ":latest: " + f.api + ":" + digest + ": the config is not the JSON of an image config"
		}},
		{"description file missing", func(f *fixture) {
			f.push(descRepo, labels("4"))
		}, func(f *fixture) string {
			d, _ := registry.New(f.desc, "", "", "")
			digest, _ := d.Digest(context.Background(), Tag)
			return "description: the image " + f.desc + ":" + digest + " has no file .onedeploy.yaml"
		}},
		{"description file too large", func(f *fixture) {
			f.pushDescription("4", bytes.Repeat([]byte{'#'}, registry.MaxFile+1))
		}, func(f *fixture) string { return "description: " }},
		{"product file invalid", func(f *fixture) {
			f.pushDescription("4", []byte("product: crafter\ndefaults: {module: docker}\nservices:\n  web: {environments: {testing: {}}}\n"))
		}, func(f *fixture) string {
			return `description: service "web": artifact is required: the service is in an environment`
		}},
		{"another product", func(f *fixture) {
			f.pushDescription("4", specOf("shop", f.api))
			f.push(apiRepo, labels("15"))
		}, func(f *fixture) string { return "description: the file is of product shop, not of crafter" }},
		{"followed ref not host/path", func(f *fixture) {
			f.pushDescription("4", specOf("crafter", "api", f.web))
			f.push(webRepo, labels("32"))
		}, func(f *fixture) string {
			return `description: artifact.ref "api": ` + registry.CheckRef("api").Error()
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			c.setup(f)
			set := f.read(NewReader(f.source()))
			want := c.want(f)
			if strings.HasSuffix(want, ": ") { // only the beginning is fixed
				if set.State != SetUnusable || !strings.HasPrefix(set.Reason, want) || !strings.Contains(set.Reason, "larger than") {
					t.Errorf("set = %s %q", set.State, set.Reason)
				}
				return
			}
			wantState(t, set, SetUnusable, want)
		})
	}
}

func TestReadKeepsTheSpecOfAFollowedRefThatIsNotHostPath(t *testing.T) {
	f := newFixture(t)
	f.pushDescription("4", specOf("crafter", "api", f.web))
	f.push(webRepo, labels("32"))
	set := f.read(NewReader(f.source()))
	if set.Spec == nil || len(set.Images) != 1 || set.Images[0] != (Image{Ref: f.web, Version: "32"}) {
		t.Errorf("set = %+v", set)
	}
}

func TestUnusableBeatsWaiting(t *testing.T) {
	f := newFixture(t)
	f.pushDescription("4", specOf("crafter", f.api, f.web))
	f.push(apiRepo, labels(""))
	set := f.read(NewReader(f.source()))
	wantState(t, set, SetUnusable, f.api+":latest has no label org.opencontainers.image.version")
}

func TestReasonListsThreeProblems(t *testing.T) {
	f := newFixture(t)
	refs := []string{f.reg.RefOf("crafter/a"), f.reg.RefOf("crafter/b"), f.reg.RefOf("crafter/c"), f.reg.RefOf("crafter/d")}
	f.pushDescription("4", specOf("crafter", refs...))
	set := f.read(NewReader(f.source()))
	want := refs[0] + ":latest does not exist; " + refs[1] + ":latest does not exist; " + refs[2] + ":latest does not exist (and 1 more)"
	wantState(t, set, SetWaiting, want)
	// The description's problems come first.
	f.reg.Untag(descRepo, "4")
	set = f.read(NewReader(f.source()))
	want = f.desc + ":4 does not exist (latest is version 4); " + refs[0] + ":latest does not exist; " + refs[1] + ":latest does not exist (and 2 more)"
	wantState(t, set, SetWaiting, want)
}

func TestReadSkipsFixedVersionsAndDisabledServices(t *testing.T) {
	f := newFixture(t)
	redis, old := f.reg.RefOf("redis"), f.reg.RefOf("crafter/old")
	file := string(specOf("crafter", f.api)) +
		"  redis: {artifact: {ref: " + redis + ", version: \"7\"}, environments: {testing: {}}}\n" +
		"  old: {artifact: {ref: " + old + "}, environments: {testing: {enabled: false}}}\n"
	f.pushDescription("4", []byte(file))
	f.push(apiRepo, labels("15"))
	set := f.read(NewReader(f.source()))
	wantState(t, set, SetReady, "")
	if f.reg.Count("HEAD", "/redis/") != 0 || f.reg.Count("HEAD", "/crafter/old/") != 0 {
		t.Errorf("requests: %+v", f.reg.Requests())
	}
	if len(set.Images) != 1 {
		t.Errorf("images = %+v", set.Images)
	}
}

func TestReadReadsASharedImageOnce(t *testing.T) {
	f := newFixture(t)
	f.pushDescription("4", specOf("crafter", f.api, f.api))
	f.push(apiRepo, labels("15"))
	set := f.read(NewReader(f.source()))
	wantState(t, set, SetReady, "")
	if n := f.reg.Count("HEAD", "/crafter/api/manifests/latest"); n != 1 {
		t.Errorf("api:latest asked %d times", n)
	}
	if len(set.Images) != 1 {
		t.Errorf("images = %+v", set.Images)
	}
}

func writePassword(t *testing.T, path, pw string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(pw+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialsOnlyToTheDescriptionHost(t *testing.T) {
	f := newFixture(t)
	f.reg.UseBasic("pull", "s3cret")
	other := rt.New(t, webRepo)
	web := other.RefOf(webRepo)
	f.pushDescription("4", specOf("crafter", f.api, web))
	f.push(apiRepo, labels("15"))
	d := other.PushLabelled(webRepo, Tag, labels("32"))
	other.TagAs(webRepo, "32", d)
	pw := filepath.Join(t.TempDir(), "password")
	writePassword(t, pw, "s3cret")
	src := f.source()
	src.Username, src.PasswordFile = "pull", pw
	set := f.read(NewReader(src))
	wantState(t, set, SetReady, "")
	for _, q := range other.Requests() {
		if q.Auth != "" {
			t.Errorf("the other host received credentials: %+v", q)
		}
	}
	if len(other.Requests()) == 0 {
		t.Error("the other host was not asked")
	}
}

func TestReaderCheck(t *testing.T) {
	f := newFixture(t)
	src := f.source()
	src.Username, src.PasswordFile = "pull", filepath.Join(t.TempDir(), "missing")
	if err := NewReader(src).Check(); err == nil || !strings.Contains(err.Error(), "password_file") {
		t.Errorf("Check with a missing password file: %v", err)
	}
	src = f.source()
	src.CAFile = "/etc/ca.pem"
	if err := NewReader(src).Check(); err == nil || !strings.Contains(err.Error(), "ca_file") {
		t.Errorf("Check with ca_file on http: %v", err)
	}
	if err := NewReader(f.source()).Check(); err != nil {
		t.Errorf("Check: %v", err)
	}
	if n := len(f.reg.Requests()); n != 0 {
		t.Errorf("Check called the registry %d times", n)
	}
}

func TestReadAsksAnUnchangedImageOnlyForItsDigests(t *testing.T) {
	f := newFixture(t)
	f.ready()
	r := NewReader(f.source())
	wantState(t, f.read(r), SetReady, "")
	before := len(f.reg.Requests())
	set := f.read(r)
	wantState(t, set, SetReady, "")
	if set.Images[0].Revision != "a1b2c3d" || !set.Images[0].Modified || set.Spec == nil {
		t.Errorf("set = %+v", set)
	}
	heads := 0
	for _, q := range f.reg.Requests()[before:] {
		if q.Method != "HEAD" {
			t.Errorf("second Read: %s %s", q.Method, q.Path)
		}
		heads++
	}
	if heads != 6 {
		t.Errorf("second Read: %d HEAD, want 2 per image", heads)
	}
	// latest moves: the image is read again.
	f.push(webRepo, labels("33"))
	set = f.read(r)
	if set.Images[1].Version != "33" {
		t.Errorf("images = %+v", set.Images)
	}
}

func TestReadKeepsABadImageWhileLatestStays(t *testing.T) {
	f := newFixture(t)
	f.push(descRepo, labels("4"))
	r := NewReader(f.source())
	first := f.read(r)
	if first.State != SetUnusable || !strings.Contains(first.Reason, "has no file") {
		t.Errorf("set = %s %q", first.State, first.Reason)
	}
	before := len(f.reg.Requests())
	wantState(t, f.read(r), SetUnusable, first.Reason)
	for _, q := range f.reg.Requests()[before:] {
		if q.Method != "HEAD" {
			t.Errorf("a bad image read again: %s %s", q.Method, q.Path)
		}
	}
}

func TestReadFailsWhenTheRegistryFails(t *testing.T) {
	f := newFixture(t)
	f.ready()
	f.reg.Fail(500)
	set, err := NewReader(f.source()).Read(context.Background())
	if err == nil || set != nil {
		t.Errorf("Read = %+v %v, want an error", set, err)
	}
}

func TestReadFailsWithoutThePasswordFile(t *testing.T) {
	f := newFixture(t)
	f.ready()
	src := f.source()
	src.Username, src.PasswordFile = "pull", filepath.Join(t.TempDir(), "missing")
	set, err := NewReader(src).Read(context.Background())
	if err == nil || set != nil || !strings.Contains(err.Error(), "password_file") {
		t.Errorf("Read = %+v %v", set, err)
	}
}

func TestReadRereadsThePasswordAfterA401(t *testing.T) {
	f := newFixture(t)
	f.ready()
	f.reg.UseBasic("pull", "old")
	pw := filepath.Join(t.TempDir(), "password")
	writePassword(t, pw, "old")
	src := f.source()
	src.Username, src.PasswordFile = "pull", pw
	r := NewReader(src)
	wantState(t, f.read(r), SetReady, "")
	// The file changes: the password is not read again while it works.
	writePassword(t, pw, "new")
	wantState(t, f.read(r), SetReady, "")
	// It is rotated in the registry: one Read fails, the next reads the file.
	f.reg.UseBasic("pull", "new")
	if _, err := r.Read(context.Background()); err == nil {
		t.Fatal("Read with the old password succeeded")
	}
	wantState(t, f.read(r), SetReady, "")
}

func TestModifiedOnlyWhenTheLabelIsTrue(t *testing.T) {
	for _, v := range []string{"true", "1", "TRUE", "yes", "false", ""} {
		f := newFixture(t)
		f.pushDescription("4", specOf("crafter", f.api))
		f.push(apiRepo, labels("15", LabelModified, v))
		set := f.read(NewReader(f.source()))
		if got := set.Images[0].Modified; got != (v == "true") {
			t.Errorf("label %q: Modified = %v", v, got)
		}
	}
}

func TestRevisionLabelIsBounded(t *testing.T) {
	long := strings.Repeat("a", 201)
	cases := map[string]string{
		"a1b2c3d":                "a1b2c3d",
		strings.Repeat("a", 200): strings.Repeat("a", 200),
		long:                     "",
		"":                       "",
		"a1b2 c3d":               "",
		"a1b2\tc3d":              "",
		"a1b2\nc3d":              "",
		"a1b2\x7fc3d":            "",
		"a1b2\u200bc3d":          "",
		"a1b2\u202ec3d":          "",
		"a1b2\u2028c3d":          "",
		"\ufeffa1b2c3d":          "",
	}
	for v, want := range cases {
		f := newFixture(t)
		f.push(descRepo, labels("4", LabelRevision, v), rt.File{Name: DescriptionFile, Body: specOf("crafter", f.api)})
		f.push(apiRepo, labels("15", LabelRevision, v))
		set := f.read(NewReader(f.source()))
		if set.Description.Revision != want || set.Images[0].Revision != want {
			t.Errorf("label %q: revisions %q %q, want %q", v, set.Description.Revision, set.Images[0].Revision, want)
		}
	}
}
