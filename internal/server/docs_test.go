package server

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The page of the API, docs/api.md, has a row for every route of the route
// table, with the kinds of tokens that may call it, and no row for a route
// that does not exist.
func TestEveryRouteIsInTheAPIPage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "api.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{} // "METHOD /path" -> the row
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "| `GET /") && !strings.HasPrefix(line, "| `POST /") {
			continue
		}
		route, _, _ := strings.Cut(strings.TrimPrefix(line, "| `"), "`")
		rows[route] = line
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
		if !strings.Contains(row, "| "+kinds+" |") {
			t.Errorf("the row of %s does not name the tokens %q: %s", rt.pattern, kinds, row)
		}
		if rt.audit != "" && !strings.Contains(row, "`"+rt.audit+"`") {
			t.Errorf("the row of %s does not name the audit action %s: %s", rt.pattern, rt.audit, row)
		}
	}
	for route := range rows {
		if !slices.Contains(patterns, route) {
			t.Errorf("docs/api.md has a row for %s, which is not a route", route)
		}
	}
}
