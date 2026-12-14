package engine

import (
	"fmt"
	"testing"
)

// TestWhereInSetMatchesValueByValue checks that a where clause's
// precomputed in-set gives the same rows as the value-by-value path,
// which extend still uses.
func TestWhereInSetMatchesValueByValue(t *testing.T) {
	data := `datatable (S: string, N: long) ["a", 1, "b", 2, "", 3, "A", 4, "c", long(null), "1", 5]`
	cases := []string{
		`S in ("a", "c")`,
		`S !in ("a", "c")`,
		`N in (1, 5)`,
		`N !in (1, 5)`,
		`S in ("1")`,
		`S in~ ("a")`,
		`S in ("a") or N in (2)`,
		`not(S in ("b"))`,
		`S in (Keys)`,
		`S !in (Keys)`,
		`N in (Nums)`,
	}
	lets := `let Keys = datatable (K: string) ["a", "b", "zz"]; let Nums = datatable (K: long) [3, 5];`
	for _, c := range cases {
		where := queryResult(t, fmt.Sprintf(`%s %s | where %s | project S, N`, lets, data, c))
		extend := queryResult(t, fmt.Sprintf(`%s %s | extend M = %s | where M == true | project S, N`, lets, data, c))
		if fmt.Sprint(where.Rows) != fmt.Sprint(extend.Rows) {
			t.Errorf("where %s = %v, value by value = %v", c, where.Rows, extend.Rows)
		}
	}
	tbl := queryResult(t, data+` | where S in ("a", "c") | count`)
	if got := fmt.Sprint(tbl.Rows[0][0]); got != "2" {
		t.Errorf(`S in ("a", "c") counted %s rows, want 2`, got)
	}
}
