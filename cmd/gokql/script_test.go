package main

import (
	"reflect"
	"testing"
)

func TestScriptStatements(t *testing.T) {
	in := `.set-or-append T <| datatable(a:long, b:string)
  [1, "x",

   2, "y"]

let n = 1;
T
| where a > n
// comment
T | count
print s = "a // not a comment"
.create-or-alter graph_model M ` + "```" + `
{ "Schema": {}
}
` + "```" + `
print 2
#crp query_language=gql
MATCH (a)-->(b)
RETURN a

print 3`
	want := []string{
		".set-or-append T <| datatable(a:long, b:string)\n  [1, \"x\",\n\n   2, \"y\"]",
		"let n = 1;\nT\n| where a > n",
		"T | count",
		`print s = "a // not a comment"`,
		".create-or-alter graph_model M ```\n{ \"Schema\": {}\n}\n```",
		"print 2",
		"#crp query_language=gql\nMATCH (a)-->(b)\nRETURN a",
		"print 3",
	}
	if got := scriptStatements(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// TestScriptStatementsContinuation covers lines that begin with a word
// no statement can begin with (by, on, and, ...), and a trailing |, ,
// or ; followed by a // comment: both continue the statement.
func TestScriptStatementsContinuation(t *testing.T) {
	in := `let since = ago(1d);
casino_observability
| where timestamp > since and event_type == "game.spin_request"   // button presses
| project correlation_id, pressed = timestamp
| join hint.strategy=shuffle kind=inner (casino_observability
    | where timestamp > since and event_type == "game.spin_result"
    | project correlation_id, cabinet, firmware, shown = timestamp) on correlation_id  // results
| summarize spins = count(), median_seconds = round(percentile((shown - pressed) / 1s, 50), 2),
    p99_seconds = round(percentile((shown - pressed) / 1s, 99), 2)
    by cabinet, firmware          // 5 cabinet/firmware pairs
| order by spins desc
T
| summarize n = count(),   // trailing comment after a comma
    m = max(x)
    by k
T
| join kind=inner (U) on Id
T
| where a > 1
    and b < 2
    or c == 3
T | order by a
    asc
print byline = 1
bytes
`
	want := []string{
		`let since = ago(1d);
casino_observability
| where timestamp > since and event_type == "game.spin_request"   // button presses
| project correlation_id, pressed = timestamp
| join hint.strategy=shuffle kind=inner (casino_observability
    | where timestamp > since and event_type == "game.spin_result"
    | project correlation_id, cabinet, firmware, shown = timestamp) on correlation_id  // results
| summarize spins = count(), median_seconds = round(percentile((shown - pressed) / 1s, 50), 2),
    p99_seconds = round(percentile((shown - pressed) / 1s, 99), 2)
    by cabinet, firmware          // 5 cabinet/firmware pairs
| order by spins desc`,
		"T\n| summarize n = count(),   // trailing comment after a comma\n    m = max(x)\n    by k",
		"T\n| join kind=inner (U) on Id",
		"T\n| where a > 1\n    and b < 2\n    or c == 3",
		"T | order by a\n    asc",
		"print byline = 1",
		"bytes",
	}
	if got := scriptStatements(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
