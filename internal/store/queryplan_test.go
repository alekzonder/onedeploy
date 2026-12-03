package store

import (
	"strings"
	"testing"
)

// TestListingsUseTheirIndexes: a listing for a product, or a product and
// an environment, reads the index of the pair instead of the whole table.
func TestListingsUseTheirIndexes(t *testing.T) {
	s, _ := openTemp(t)
	for _, c := range []struct{ table, index string }{
		{"plans", "plans_pair"}, {"deployments", "deployments_pair"}, {"audit", "audit_pair"},
	} {
		for _, pair := range [][2]string{{"crafter", ""}, {"crafter", "testing"}} {
			q, args := pairListQuery("SELECT id FROM "+c.table, pair[0], pair[1], 50)
			rows, err := s.db.Query("EXPLAIN QUERY PLAN "+q, args...)
			if err != nil {
				t.Fatal(err)
			}
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			_ = rows.Close()
			if text := strings.Join(plan, "; "); !strings.Contains(text, "USING INDEX "+c.index) && !strings.Contains(text, "USING COVERING INDEX "+c.index) {
				t.Errorf("%s %q: %s", c.table, pair, text)
			}
		}
	}
}
