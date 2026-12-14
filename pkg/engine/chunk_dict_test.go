package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LaurieRhodes/vortex-go/encoding"
)

// TestChunkDictLargeDictionary covers a string column with more
// distinct values than the shared dictionary holds, so each extent
// stores its own dictionary and every chunk refers to it. Results
// through the columnar paths (which decode that dictionary once) must
// match the row engine.
func TestChunkDictLargeDictionary(t *testing.T) {
	eng := diskEngineEmpty(t)
	diskExec(t, eng, `.create table D (S: string, N: long)`)
	const distinct = sharedDictCap + 4000
	diskExec(t, eng, fmt.Sprintf(`.set-or-append D <| range i from 0 to %d step 1 | project S = strcat("v", i %% %d), N = i`, 10*distinct-1, distinct))

	// The column really is stored with a large per-extent dictionary.
	td := eng.Catalog.GetTable("D")
	iter, f, _, err := eng.openExtentChunks(td.Extents[0].FilePath, []string{"S"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	chunks, largeDict := 0, 0
	for iter.Next() {
		arr := iter.Result().Columns["S"]
		if _, vals, ok, _ := encoding.DictStringParts(arr); ok && len(vals) >= chunkDictMinValues {
			largeDict++
		}
		chunks++
	}
	f.Close()
	if chunks < 2 || largeDict != chunks {
		t.Fatalf("want a multi-chunk extent with a large dictionary in every chunk; got %d chunks, %d with one", chunks, largeDict)
	}

	queries := []string{
		`D | where S in ("v1", "v69000", "absent") | project N, S`,
		`D | where S == "v123" | project N`,
		`D | where S !in ("v1") | count`,
		`D | where S startswith "v6999" | summarize C = count() by S | order by S asc`,
		// Each S appears ten times, so a top-N by S alone has ties,
		// which KQL leaves unordered: compare the keys only there, and
		// whole rows where the keys are tie-free. The table is one
		// extent of many chunks, scanned chunk-parallel.
		`D | where N > 5 | top 3 by S desc | project S`,
		`D | top 25 by S desc | project S`,
		`D | where S startswith "v1" | top 40 by S asc | project S`,
		`D | sort by S desc, N asc | take 12`,
		`D | top 30 by N desc`,
		`D | where S in ("v5", "v6") | project N`,
	}
	for _, q := range queries {
		bar := strings.Index(q, "|")
		fast := tableCSV(t, diskQuery(t, eng, q))
		slow := tableCSV(t, diskQuery(t, eng, q[:bar]+`| where 1 == 1 `+q[bar:]))
		if fast != slow {
			t.Errorf("mismatch for %q:\ncolumnar:\n%s\nrow engine:\n%s", q, fast, slow)
		}
	}
	// Tied rows are chosen the same way every time.
	first := tableCSV(t, diskQuery(t, eng, `D | top 25 by S desc`))
	for i := 0; i < 5; i++ {
		if again := tableCSV(t, diskQuery(t, eng, `D | top 25 by S desc`)); again != first {
			t.Fatalf("top-N with ties differs between runs:\n%s\n%s", first, again)
		}
	}
	tbl := diskQuery(t, eng, `D | where S in ("v1", "v69000", "absent") | count`)
	expectCell(t, tbl, 0, 0, "20")
	if n := len(eng.chunkDicts.order); n == 0 {
		t.Error("no dictionary was memoised")
	}
}
