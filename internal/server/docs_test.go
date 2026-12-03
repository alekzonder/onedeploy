package server

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// routeRow is a row of the table of routes of docs/api.md: | `METHOD
// /path` | tokens | audit | what |, for any method.
var routeRow = regexp.MustCompile("^\\| `([A-Z]+ /[^`]*)` \\| ([^|]*) \\| ([^|]*) \\| ")

// The page of the API, docs/api.md, has a row for every route of the route
// table, with the kinds of tokens that may call it and its audit action (-
// for a route that is not audited), and no row for a route that does not
// exist.
func TestEveryRouteIsInTheAPIPage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "api.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{} // "METHOD /path" -> tokens, audit
	for _, line := range strings.Split(string(data), "\n") {
		if m := routeRow.FindStringSubmatch(line); m != nil {
			if _, dup := rows[m[1]]; dup {
				t.Errorf("docs/api.md has two rows for %s", m[1])
			}
			rows[m[1]] = []string{m[2], m[3]}
		}
	}
	e := newEnv(t)
	var patterns []string
	for _, rt := range e.s.routes {
		patterns = append(patterns, rt.pattern)
		row, ok := rows[rt.pattern]
		if !ok {
			t.Errorf("docs/api.md has no row for %s", rt.pattern)
			continue
		}
		kinds := "none"
		if len(rt.kinds) > 0 {
			var names []string
			for _, k := range rt.kinds {
				names = append(names, string(k))
			}
			kinds = strings.Join(names, ", ")
		}
		if row[0] != kinds {
			t.Errorf("the row of %s names the tokens %q, want %q", rt.pattern, row[0], kinds)
		}
		audit := "-"
		if rt.audit != "" {
			audit = "`" + rt.audit + "`"
		}
		if row[1] != audit {
			t.Errorf("the row of %s names the audit action %q, want %q", rt.pattern, row[1], audit)
		}
	}
	for route := range rows {
		if !slices.Contains(patterns, route) {
			t.Errorf("docs/api.md has a row for %s, which is not a route", route)
		}
	}
}
