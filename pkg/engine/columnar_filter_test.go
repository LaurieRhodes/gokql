package engine

import (
	"strings"
	"testing"

	"github.com/LaurieRhodes/gokql/pkg/parser"
)

// TestColumnarFilterDifferential runs each query through the columnar
// filter path and through the row engine (forced by a leading
// `where 1 == 1`, which no vector predicate can express) and requires
// identical results: rows, order, values and schema.
func TestColumnarFilterDifferential(t *testing.T) {
	eng := aggEngine(t)
	diskExec(t, eng, `.create table T2 (Id: long, D: datetime, Dyn: dynamic, S: string, B: bool, R: real)`)
	diskExec(t, eng, `.ingest inline into table T2 <| 1,2024-01-01T00:00:00Z,"{""a"":1}",x,true,1.5
2,,"[1,2]",,false,
3,2024-02-01T12:30:00Z,,y,,2.5
4,2024-03-01T00:00:00Z,"""s""",x,true,-1`)

	lets := `let H = datatable (K: string) ["host1", "host4", "nohost"]; `
	queries := []string{
		`A | where Host == "host2" | project Id, Host`,
		`A | where Host in ("host1", "host3") | extend X = Id * 2`,
		`A | where Host !in ("host1") | where Id > 100 | summarize C = count() by Host | order by Host asc`,
		`A | where Host in (H) | project Id, Host`,
		`A | where Host !in (H) | count`,
		`A | where Id between (10 .. 20) | project Id, Score`,
		`A | where Score >= 10.0 and Host != "host0" | order by Id asc`,
		`A | where Small != 3 | project Small, Id`,
		`A | where Host in ("host1") | take 3`,
		`A | where Host has "host" | where Id < 5`,
		`A | where Host in ("nohost")`,
		`T2 | where S == ""`,
		`T2 | where S in ("", "x")`,
		`T2 | where S !in ("x")`,
		`T2 | where Id > 1`,
		`T2 | where S in ("x") | project Dyn, D, B, R`,
	}
	for _, q := range queries {
		bar := strings.Index(q, "|")
		fast := tableCSV(t, diskQuery(t, eng, lets+q))
		slow := tableCSV(t, diskQuery(t, eng, lets+q[:bar]+`| where 1 == 1 `+q[bar:]))
		if fast != slow {
			t.Errorf("differential mismatch for %q:\ncolumnar:\n%s\nrow engine:\n%s", q, fast, slow)
		}
	}
}

// TestColumnarFilterPlanGate checks which leading where clauses the
// columnar filter takes.
func TestColumnarFilterPlanGate(t *testing.T) {
	eng := aggEngine(t)
	schema := eng.Catalog.GetTable("A").Schema
	for q, want := range map[string]bool{
		`A | where Host == "h"`:                true,
		`A | where Host in ("a", "b")`:         true,
		`A | where Host !in ("a")`:             true,
		`A | where Host in~ ("a")`:             false,
		`A | where Id in (1, 2)`:               false,
		`A | where Host in (strcat("a"))`:      false,
		`A | where 1 == 1`:                     false,
		`A | where Host == "h" or Id > 3`:      false,
		`A | project Id | where Id > 3`:        false,
		`A | where Id > 3 | where Host == "h"`: true,
	} {
		st, err := parser.Parse(q)
		if err != nil {
			t.Fatal(err)
		}
		_, _, ok := planColumnarFilter(eng, st.(*parser.Query).Operators, &schema)
		if ok != want {
			t.Errorf("%s: planned %v, want %v", q, ok, want)
		}
	}
}
