package intake

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	rt "github.com/alekzonder/onedeploy/internal/registry/registrytest"
	"github.com/alekzonder/onedeploy/internal/server/config"
)

const fullRevision = "81cb4fb5f949dc3d109b953e048a58780388d663"

func strictHarness(t *testing.T) (*harness, *clock) {
	h, c := newAutoHarness(t)
	h.cfg.Products["crafter"].Environments["testing"] = config.Environment{RequireDeployConfig: true, Deploy: config.DeployAuto}
	h.w = h.restart(c)
	return h, c
}

func (h *harness) manifest(version, digest string) {
	m := fmt.Sprintf(`{"revision":%q,"images":[{"ref":%q,"version":"2","digest":%q}]}`, fullRevision, h.api, digest)
	h.push(descRepo, labels(version, LabelRevision, fullRevision, "io.onebuilder.release.v1", m), rt.File{Name: DescriptionFile, Body: specOf("crafter", h.api, h.api)})
}

func TestStrictRelease(t *testing.T) {
	h, c := strictHarness(t)
	h.pushDescription("12", specOf("crafter", h.api))
	d := h.push(apiRepo, labels("2"))
	h.look()
	c.advance(time.Hour)
	h.reportOf(true, true, apiBuilt)
	h.look()
	h.wantReleases(0)
	if _, _, err := h.w.Create("crafter", "", "ops"); err == nil {
		t.Fatal("bypassed with create")
	}
	if _, _, err := Accept(h.w.st, h.cfg, "crafter", exampleRelease(t, "push"), "ops"); err == nil {
		t.Fatal("bypassed with push")
	}
	h.reportOf(false, true, webFailed)
	h.manifest("13", d)
	h.push(apiRepo, labels("3"))
	h.look()
	row := h.wantReleases(1)[0]
	if row.Proof == nil || row.Proof.Digests[h.api] != d || row.Revision != fullRevision {
		t.Fatalf("bad proof: %+v", row)
	}
	if err := VerifyProof(context.Background(), h.cfg.Products["crafter"].Registry, row); err != nil {
		t.Fatal(err)
	}
	h.w = h.restart(c)
	h.look()
	h.wantReleases(1)
	h.push(apiRepo, labels("2", LabelRevision, "replaced"))
	if err := VerifyProof(context.Background(), h.cfg.Products["crafter"].Registry, row); err == nil {
		t.Fatal("accepted overwritten tag")
	}
	if l := h.look(); l.Set.State == SetReady {
		t.Fatal("accepted invalid digest")
	}
	h.wantReleases(1)
}

func TestManifestWaitSurvivesRestart(t *testing.T) {
	h, c := strictHarness(t)
	h.pushDescription("12", specOf("crafter", h.api))
	d := h.push(apiRepo, labels("2"))
	h.look()
	c.advance(autoWait)
	var events []string
	restart := func() {
		h.w = h.restart(c)
		h.w.OnManifestWait(func(product, reason string) { events = append(events, reason) })
	}
	restart()
	h.look()
	restart()
	h.look()
	if len(events) != 1 || !strings.Contains(events[0], "deploy-config") {
		t.Fatalf("waiting: %v", events)
	}
	h.manifest("13", d)
	h.look()
	h.look()
	if len(events) != 2 || events[1] != "" {
		t.Fatalf("recovery: %v", events)
	}
}

func TestManifestMixedEnvironmentsAndNoDowngrade(t *testing.T) {
	h, c := strictHarness(t)
	h.cfg.Products["crafter"].Environments["ordinary"] = config.Environment{Deploy: config.DeployApprove}
	h.w = h.restart(c)
	h.pushDescription("1", specOf("crafter", h.api))
	d := h.push(apiRepo, labels("2"))
	h.look()
	c.advance(time.Hour)
	h.look()
	if h.wantReleases(1)[0].Proof != nil {
		t.Fatal("proved a legacy release")
	}
	h.manifest("2", d)
	h.look()
	rows := h.wantReleases(2)
	if rows[0].Proof == nil {
		t.Fatal("missing proof")
	}
	if row, err := h.w.st.LatestProvenRelease("crafter", 1); err != nil || row != nil {
		t.Fatal("eligibility ignored the limit")
	}
	h.pushDescription("3", specOf("crafter", h.api))
	h.reportOf(true, true, apiBuilt)
	h.w = h.restart(c)
	h.look()
	c.advance(time.Hour)
	h.look()
	h.wantReleases(2)
	if _, _, err := Accept(h.w.st, h.cfg, "crafter", exampleRelease(t, "late"), "ops"); err == nil {
		t.Fatal("downgraded to release push")
	}
}

func TestRejectInvalidManifests(t *testing.T) {
	h, _ := strictHarness(t)
	d := h.push(apiRepo, labels("2"))
	image := fmt.Sprintf(`{"ref":%q,"version":"2","digest":%q}`, h.api, d)
	for _, tc := range []struct {
		name, images, revision string
		spec                   []byte
	}{
		{"duplicate", image + "," + image, fullRevision, specOf("crafter", h.api)},
		{"missing", image, fullRevision, specOf("crafter", h.api, h.web)},
		{"extra", image, fullRevision, specOf("crafter", h.web)},
		{"revision", image, strings.Repeat("a", 40), specOf("crafter", h.api)},
		{"invalid", strings.Replace(image, d, "bad", 1), fullRevision, specOf("crafter", h.api)},
		{"fixed", image, fullRevision, []byte(strings.Replace(string(specOf("crafter", h.api)), "{ref:", `{version: "3", ref:`, 1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"revision":%q,"images":[%s]}`, tc.revision, tc.images)
			h.push(descRepo, labels("3", LabelRevision, fullRevision, manifestLabel, raw), rt.File{Name: DescriptionFile, Body: tc.spec})
			if look := h.look(); look.Set == nil || look.Set.State != SetUnusable {
				t.Fatalf("invalid set %v", look)
			}
		})
	}
	h.wantReleases(0)
}

func TestOverwriteDescription(t *testing.T) {
	h, _ := strictHarness(t)
	h.manifest("2", h.push(apiRepo, labels("2")))
	h.look()
	h.wantReleases(1)
	h.manifest("2", h.push(apiRepo, labels("2", LabelRevision, "changed")))
	if l := h.look(); l.Set.State != SetUnusable {
		t.Fatal("mutable deploy-config")
	}
	h.wantReleases(1)
}

func TestImmutableManifestTags(t *testing.T) {
	h, _ := strictHarness(t)
	d := h.push(apiRepo, labels("2"))
	h.manifest("latest", d)
	h.look()
	h.wantReleases(0)
	h.manifest("10", d)
	h.look()
	h.manifest("11", d)
	h.look()
	h.wantReleases(2)
	h.manifest("12", h.push(apiRepo, labels("2", LabelRevision, "replaced")))
	if l := h.look(); l.Set.State != SetUnusable {
		t.Fatal("accepted reused service version")
	}
	h.wantReleases(2)
}

func TestUnreadManifestCannotCreate(t *testing.T) {
	h, _ := strictHarness(t)
	h.reg.Fail(500)
	h.look()
	if _, d, err := h.w.Create("crafter", "key", "ops"); err == nil || d.State != StateUnread {
		t.Fatal(d, err)
	}
}

func TestWaitDiagnostics(t *testing.T) {
	h, c := strictHarness(t)
	var events []string
	h.w.OnManifestWait(func(_, reason string) { events = append(events, reason) })
	p := h.w.products["crafter"]
	for i := range 3 {
		if err := h.w.recordWait(t.Context(), p, nil, fmt.Errorf("timeout %d", i)); err != nil {
			t.Fatal(err)
		}
		c.advance(autoWait)
	}
	if len(events) != 1 {
		t.Fatal(events)
	}
	h.manifest("1", h.push(apiRepo, labels("2")))
	set := h.look().Set
	h.push(apiRepo, labels("3"))
	h.look()
	c.advance(autoWait)
	h.look()
	h.reg.Fail(500)
	if err := h.w.recordWait(t.Context(), p, set, nil); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[1] != "" || events[2] == "" {
		t.Fatal(events)
	}
}

func TestWaitClearsWithoutServiceLatest(t *testing.T) {
	h, c := strictHarness(t)
	h.reg.Fail(500)
	h.look()
	c.advance(autoWait)
	h.look()
	h.reg.Fail(0)
	h.manifest("1", h.push(apiRepo, labels("2")))
	h.reg.Untag(apiRepo, Tag)
	h.look()
	h.wantReleases(1)
	if wait, err := h.w.st.ManifestWait("crafter"); err != nil || wait.Reason != "" {
		t.Fatal(wait, err)
	}
}
