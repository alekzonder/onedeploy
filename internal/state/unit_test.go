package state

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/alekzonder/onedeploy/internal/names"
)

func TestSlotName(t *testing.T) {
	h := func(v string) string { s := sha256.Sum256([]byte(v)); return hex.EncodeToString(s[:])[:8] }
	for v, want := range map[string]string{
		"8": "8", "1-hotfix": "1-hotfix", "1.2.3": "1-2-3-" + h("1.2.3"), "V2": "v2-" + h("V2"),
		"_x": "x-" + h("_x"), "...": "v-" + h("..."),
		strings.Repeat("a", 41): strings.Repeat("a", 31) + "-" + h(strings.Repeat("a", 41)),
	} {
		got := SlotName(v)
		if got != want || names.Check("slot", got) != nil {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
	}
	if SlotName("1.2") == SlotName("1-2") || SlotName("V1") == SlotName("v1") {
		t.Error("different versions share a slot")
	}
}

func TestUnits(t *testing.T) {
	plain := Service{Module: "m", Artifact: Artifact{Ref: "r", Version: "8"}}
	if u := plain.Units("web"); len(u) != 1 || u[0].Slot != "" || u[0].Name() != "web" || !u[0].Current {
		t.Fatalf("%+v", u)
	}
	svc := plain
	svc.KeepVersions, svc.Kept = 2, []Kept{{Version: "7", Revision: "r7"}, {Version: "6"}}
	u := svc.Units("web")
	if len(u) != 3 {
		t.Fatalf("%+v", u)
	}
	for i, want := range []string{"web@8", "web@7", "web@6"} {
		if got := u[i].Name(); got != want {
			t.Errorf("unit %d: %q, want %q", i, got, want)
		}
		if u[i].Current != (i == 0) {
			t.Errorf("unit %d: current %v", i, u[i].Current)
		}
		if u[i].Spec.KeepVersions != 0 || u[i].Spec.Kept != nil || u[i].Service != "web" {
			t.Errorf("unit %d: %+v", i, u[i])
		}
	}
	if a := u[1].Spec.Artifact; a != (Artifact{Ref: "r", Version: "7", Revision: "r7"}) {
		t.Errorf("artifact of web@7: %+v", a)
	}
	other := svc
	other.Kept = []Kept{{Version: "7"}, {Version: "5"}}
	if !u[1].Spec.SameRelease(other.Units("web")[1].Spec) {
		t.Error("the slot of 7 depends on the rest of kept")
	}
	empty := plain
	empty.KeepVersions = 2
	if u := empty.Units("web"); len(u) != 1 || u[0].Name() != "web@8" || u[0].Slot != "8" || !u[0].Current {
		t.Errorf("no kept: %+v", u)
	}
	if UnitName("web", "") != "web" || UnitName("web", "7") != "web@7" {
		t.Error("UnitName")
	}
}

func TestParseRefusesVersionsThatShareASlot(t *testing.T) {
	slot := SlotName("1.2")
	doc := fmt.Sprintf("format: 1\nproduct: p\nenvironment: e\nservices:\n  s:\n    module: docker\n"+
		"    artifact: {ref: r, version: \"1.2\"}\n    keep_versions: 1\n    kept: [{version: %q}]\n", slot)
	_, err := Parse([]byte(doc))
	want := fmt.Sprintf(`state: service "s": versions "1.2" and %q share the slot %q`, slot, slot)
	if err == nil || err.Error() != want {
		t.Fatalf("%v", err)
	}
}
