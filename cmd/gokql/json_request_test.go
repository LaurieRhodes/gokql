package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/LaurieRhodes/gokql/pkg/catalog"
	"github.com/LaurieRhodes/gokql/pkg/engine"
)

func TestParseJSONRequestsStrict(t *testing.T) {
	for _, in := range []string{
		`['My Table'] | take 1`,
		`["T"]`,
		`[]`,
		`{"query": "print 1"}`,
		`{"csl": ""}`,
		`{"csl": "print 1"} trailing`,
		`print x = "{\"csl\": 1}"`,
		`datatable(a:long)[1]`,
	} {
		if _, _, ok := parseJSONRequests([]byte(in)); ok {
			t.Errorf("%q was taken as a JSON request", in)
		}
	}
	reqs, single, ok := parseJSONRequests([]byte(" {\"csl\": \"print 1\", \"id\": 7}\n"))
	if !ok || !single || len(reqs) != 1 || reqs[0].Csl != "print 1" {
		t.Fatalf("object request not recognised: %v %v %v", reqs, single, ok)
	}
	reqs, single, ok = parseJSONRequests([]byte(`[{"csl": "print 1"}, {"csl": "print 2"}]`))
	if !ok || single || len(reqs) != 2 {
		t.Fatalf("array request not recognised: %v %v %v", reqs, single, ok)
	}
}

type reply struct {
	ID           *int    `json:"id"`
	OK           bool    `json:"ok"`
	Error        string  `json:"error"`
	ElapsedMs    float64 `json:"elapsedMs"`
	RowsAppended *int64  `json:"rowsAppended"`
	Tables       []struct {
		Name     string                        `json:"name"`
		Columns  []struct{ Name, Type string } `json:"columns"`
		RowCount int                           `json:"rowCount"`
		Rows     []map[string]any              `json:"rows"`
	} `json:"tables"`
}

func TestRunJSONRequests(t *testing.T) {
	st := &replState{eng: engine.New(catalog.NewMemory()), mode: "table"}
	reqs, single, _ := parseJSONRequests([]byte(`[
		{"id": 1, "csl": ".create table T (Id: string, Claim: string, N: long)"},
		{"id": 2, "csl": ".set-or-append T <| datatable(Id:string, Claim:string, N:long)[\"A\", \"x, (y); \\\"q\\\"\", 1, \"B\", \"b\", 2]"},
		{"id": 3, "csl": "T | order by N asc"},
		{"id": 4, "csl": "T | where nope == 1"}
	]`))
	var out bytes.Buffer
	if st.runJSONRequests(reqs, single, &out) {
		t.Fatal("expected overall failure from request 4")
	}
	var rs []reply
	if err := json.Unmarshal(out.Bytes(), &rs); err != nil {
		t.Fatalf("reply is not JSON: %v\n%s", err, out.String())
	}
	if len(rs) != 4 || !rs[0].OK || !rs[1].OK || !rs[2].OK || rs[3].OK || rs[3].Error == "" {
		t.Fatalf("unexpected ok/error pattern: %s", out.String())
	}
	if rs[1].RowsAppended == nil || *rs[1].RowsAppended != 2 {
		t.Errorf("rowsAppended should be 2: %s", out.String())
	}
	if *rs[2].ID != 3 || rs[2].Tables[0].RowCount != 2 || rs[2].Tables[0].Rows[0]["Claim"] != `x, (y); "q"` {
		t.Errorf("query rows wrong: %s", out.String())
	}
	if rs[2].Tables[0].Columns[2].Type != "long" || rs[2].Tables[0].Rows[1]["N"] != float64(2) {
		t.Errorf("typed column or value wrong: %s", out.String())
	}

	var one bytes.Buffer
	reqs, single, _ = parseJSONRequests([]byte(`{"csl": "print a = 1"}`))
	if !st.runJSONRequests(reqs, single, &one) {
		t.Fatal("single request failed")
	}
	var r reply
	if err := json.Unmarshal(one.Bytes(), &r); err != nil || !r.OK || len(r.Tables) != 1 {
		t.Errorf("single reply wrong: %v %s", err, one.String())
	}
}
