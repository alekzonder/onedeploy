package state

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/alekzonder/onedeploy/internal/params"
)

// Action is what a change does to a service.
type Action string

// The actions of a change.
const (
	Create Action = "create"
	Update Action = "update"
	Remove Action = "remove"
	None   Action = "none"
)

// Change is the difference of one service between two states.
type Change struct {
	Service string
	Action  Action
	Fields  []string // for Update, sorted: "keep_versions", "kept", "module", "version", "secrets", "where", "params.<top-level key>"
	From    *Service // nil for Create
	To      *Service // nil for Remove
}

// Diff compares two sets of services; the result is sorted by service name
// and lists unchanged services with None.
func Diff(from, to map[string]Service) []Change {
	seen := map[string]bool{}
	var names []string
	for _, m := range []map[string]Service{from, to} {
		for name := range m {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	out := make([]Change, 0, len(names))
	for _, name := range names {
		f, inFrom := from[name]
		t, inTo := to[name]
		c := Change{Service: name}
		if inFrom {
			c.From = &f
		}
		if inTo {
			c.To = &t
		}
		switch {
		case !inFrom:
			c.Action = Create
		case !inTo:
			c.Action = Remove
		default:
			c.Fields = changedFields(f, t)
			c.Action = None
			if len(c.Fields) > 0 {
				c.Action = Update
			}
		}
		out = append(out, c)
	}
	return out
}

func changedFields(a, b Service) []string {
	var fields []string
	if a.Module != b.Module {
		fields = append(fields, "module")
	}
	if a.Artifact.Ref != b.Artifact.Ref || a.Artifact.Version != b.Artifact.Version {
		fields = append(fields, "version")
	}
	if a.Artifact.Digest != b.Artifact.Digest {
		fields = append(fields, "digest")
	}
	if a.KeepVersions != b.KeepVersions {
		fields = append(fields, "keep_versions")
	}
	if !sameKept(a.Kept, b.Kept) {
		fields = append(fields, "kept")
	}
	if len(secretChanges(a.Secrets, b.Secrets)) > 0 {
		fields = append(fields, "secrets")
	}
	if len(a.Where) != len(b.Where) || (len(a.Where) > 0 && !reflect.DeepEqual(a.Where, b.Where)) {
		fields = append(fields, "where")
	}
	keys := map[string]bool{}
	for k := range a.Params {
		keys[k] = true
	}
	for k := range b.Params {
		keys[k] = true
	}
	for k := range keys {
		va, ina := a.Params[k]
		vb, inb := b.Params[k]
		if ina != inb || !params.Equal(params.Map{k: va}, params.Map{k: vb}) {
			fields = append(fields, "params."+k)
		}
	}
	sort.Strings(fields)
	return fields
}

// Summary is a one-line description of the change.
func (c Change) Summary() string {
	switch c.Action {
	case Create:
		return "+ " + c.Service + "  " + c.To.Artifact.Text()
	case Remove:
		return "- " + c.Service + "  " + c.From.Artifact.Version
	case None:
		return "= " + c.Service + "  " + c.To.Artifact.Text()
	}
	var parts []string
	versionChanged := false
	for _, f := range c.Fields {
		switch f {
		case "version":
			versionChanged = true
		case "secrets":
			parts = append(parts, secretChanges(c.From.Secrets, c.To.Secrets)...)
		case "keep_versions":
			parts = append(parts, fmt.Sprintf("keep_versions %d (was %d)", c.To.KeepVersions, c.From.KeepVersions))
		case "kept":
			parts = append(parts, "kept "+keptText(c.To)+" (was "+keptText(c.From)+")")
		default:
			parts = append(parts, f)
		}
	}
	line := "~ " + c.Service + "  "
	rest := strings.Join(parts, ", ")
	if versionChanged {
		line += c.From.Artifact.Text() + " -> " + c.To.Artifact.Text()
		if rest != "" {
			line += ", " + rest
		}
		return line
	}
	return line + rest
}

// keptText is the versions of kept joined by ", ", or "none".
func keptText(s *Service) string {
	if len(s.Kept) == 0 {
		return "none"
	}
	return strings.Join(s.KeptVersions(), ", ")
}

func secretChanges(from, to Secrets) []string {
	names := map[string]bool{}
	for n := range from {
		names[n] = true
	}
	for n := range to {
		names[n] = true
	}
	var out []string
	for _, n := range slices.Sorted(maps.Keys(names)) {
		f, inFrom := from[n]
		t, inTo := to[n]
		switch {
		case !inFrom:
			out = append(out, "secrets: +"+n)
		case !inTo:
			out = append(out, "secrets: -"+n)
		case f != t:
			out = append(out, fmt.Sprintf("secrets: %s %d -> %d", n, f, t))
		}
	}
	return out
}
