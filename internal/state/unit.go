package state

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/alekzonder/onedeploy/internal/names"
)

// Unit is what runs on a host as one whole: a service without
// keep_versions, or one slot (one version) of a service with keep_versions.
type Unit struct {
	Service string
	Slot    string  // "" for a service without keep_versions
	Current bool    // the unit of artifact.version
	Spec    Service // the service with this unit's artifact; KeepVersions 0, Kept nil
}

// Name is how the unit is shown: UnitName of its service and slot.
func (u Unit) Name() string {
	return UnitName(u.Service, u.Slot)
}

// UnitName is "service" for a service without a slot and "service@slot"
// for a slot.
func UnitName(service, slot string) string {
	if slot == "" {
		return service
	}
	return service + "@" + slot
}

// slotNameMax is how much of a cleaned version a slot name keeps: with "-"
// and 8 characters of the hash the name stays within 40 characters.
const slotNameMax = 31

// SlotName is the slot of a version: the version itself when it is a valid
// name; otherwise the version lower-cased, every character outside
// [a-z0-9-] replaced by "-", leading "-" trimmed, cut to 31 characters ("v"
// when nothing is left), then "-" and the first 8 hex characters of the
// sha256 of the version, so that versions that differ only in such
// characters get different slots. A version can still get the slot of
// another one ("1.2" and "1-2-77ac319b"): CheckSlots refuses that.
func SlotName(version string) string {
	if names.Check("slot", version) == nil {
		return version
	}
	var b strings.Builder
	for _, r := range strings.ToLower(version) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	base := strings.TrimLeft(b.String(), "-")
	if len(base) > slotNameMax {
		base = base[:slotNameMax]
	}
	if base == "" {
		base = "v"
	}
	sum := sha256.Sum256([]byte(version))
	return base + "-" + hex.EncodeToString(sum[:])[:8]
}

// Units are the units of the service named name: one unit with slot "" for
// a service without keep_versions; otherwise a slot for the current version
// first, then one for every entry of kept, in its order.
func (s Service) Units(name string) []Unit {
	current := s
	current.KeepVersions, current.Kept = 0, nil
	if s.KeepVersions == 0 {
		return []Unit{{Service: name, Current: true, Spec: current}}
	}
	units := []Unit{{Service: name, Slot: SlotName(s.Artifact.Version), Current: true, Spec: current}}
	for _, k := range s.Kept {
		spec := current
		spec.Artifact = Artifact{Ref: s.Artifact.Ref, Version: k.Version, Revision: k.Revision, Modified: k.Modified, Digest: k.Digest}
		units = append(units, Unit{Service: name, Slot: SlotName(k.Version), Spec: spec})
	}
	return units
}

// CheckSlots fails when two versions of the service share a slot name.
func (s Service) CheckSlots() error {
	versionOf := map[string]string{}
	for _, u := range s.Units("") {
		if v, ok := versionOf[u.Slot]; ok {
			return fmt.Errorf("versions %q and %q share the slot %q", v, u.Spec.Artifact.Version, u.Slot)
		}
		versionOf[u.Slot] = u.Spec.Artifact.Version
	}
	return nil
}
