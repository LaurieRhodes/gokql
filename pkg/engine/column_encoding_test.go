package engine

import (
	"math"
	"strings"
	"testing"

	"github.com/LaurieRhodes/gokql/pkg/parser"
)

func TestVector16Codec(t *testing.T) {
	in := []float64{0, 1, -1, 0.5, 3.14159265, -2.71828, 1e-30, 65504, 1e30}
	s, err := encodeVector16(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, vector16Prefix) {
		t.Fatalf("prefix: %q", s)
	}
	out, ok := decodeCompactVector(s)
	if !ok || len(out) != len(in) {
		t.Fatalf("decode: ok=%v len=%d", ok, len(out))
	}
	for i := range in {
		// bfloat16 keeps 8 significant bits: relative error under 2^-8.
		if in[i] == 0 {
			if out[i] != 0 {
				t.Errorf("[%d] 0 -> %v", i, out[i])
			}
			continue
		}
		if rel := math.Abs(out[i]-in[i]) / math.Abs(in[i]); rel > 1.0/256 {
			t.Errorf("[%d] %v -> %v (relative error %v)", i, in[i], out[i], rel)
		}
	}
	// Exactly representable values survive unchanged; ties round to even.
	for _, c := range []struct{ in, want float64 }{{1, 1}, {0.5, 0.5}, {1 + 1.0/256, 1}, {1 + 3.0/256, 1 + 4.0/256}} {
		s, _ := encodeVector16([]float64{c.in})
		v, _ := decodeCompactVector(s)
		if v[0] != c.want {
			t.Errorf("%v -> %v, want %v", c.in, v[0], c.want)
		}
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), 3.4e38} {
		if _, err := encodeVector16([]float64{1, bad}); err == nil {
			t.Errorf("%v encoded without error", bad)
		}
	}
	// A truncated payload (odd byte count) fails closed.
	if _, ok := decodeCompactVector(vector16Prefix + "AAAA"); ok {
		t.Error("3-byte vec16 payload decoded")
	}
}

func TestVector16EncodingPolicy(t *testing.T) {
	eng := diskEngineEmpty(t)
	diskExec(t, eng, `.create table V (Id: string, Vec: dynamic, N: long)`)
	diskExec(t, eng, `.set-or-append V <| datatable(Id:string, Vec:dynamic, N:long) ["a", dynamic([1.0, 0.0, 0.5, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0]), 1]`)
	diskExec(t, eng, `.alter column V.Vec policy encoding type='Vector16'`)
	diskExec(t, eng, `.set-or-append V <| datatable(Id:string, Vec:dynamic, N:long) ["b", dynamic([0.25, 1.0, -0.5, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0]), 2, "c", dynamic({"k": 1}), 3, "d", dynamic(null), 4]`)

	tbl := diskQuery(t, eng, `V | extend P = substring(tostring(Vec), 0, 10) | order by Id asc | project Id, P`)
	for i, want := range []string{"", "kql.vec16:", `{"k":1}`, ""} {
		got := tbl.Rows[i][1]
		if i == 0 {
			if s, _ := got.(string); strings.HasPrefix(s, vector16Prefix) {
				t.Errorf("row written before the policy was re-encoded: %v", got)
			}
			continue
		}
		if i == 2 || i == 3 {
			if s, _ := got.(string); strings.HasPrefix(s, "kql.") {
				t.Errorf("non-vector value %d was encoded: %v", i, got)
			}
			continue
		}
		if got != want {
			t.Errorf("row %d stored as %v, want prefix %s", i, got, want)
		}
	}

	// Similarity reads the 16-bit form, on the fast path and the row path.
	for _, q := range []string{
		`V | extend S = series_cosine_similarity(Vec, dynamic([0.25, 1.0, -0.5, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0])) | top 1 by S desc | project Id`,
		`V | where 1 == 1 | extend S = series_cosine_similarity(Vec, dynamic([0.25, 1.0, -0.5, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0])) | order by S desc | take 1 | project Id`,
	} {
		expectCell(t, diskQuery(t, eng, q), 0, 0, "b")
	}
	expectCell(t, diskQuery(t, eng, `V | where Id == "b" | project L = array_length(Vec)`), 0, 0, "16")

	// Maintenance copies rows exactly as stored: .compact, .merge and
	// .delete records change no stored vector.
	before := tableCSV(t, diskQuery(t, eng, `V | order by Id asc | project Id, S = tostring(Vec)`))
	diskExec(t, eng, `.compact table V`)
	diskExec(t, eng, `.merge table V extents`)
	diskExec(t, eng, `.delete table V records <| V | where Id == "zzz"`)
	diskExec(t, eng, `.delete table V records <| V | where Id == "d"`)
	after := tableCSV(t, diskQuery(t, eng, `V | order by Id asc | project Id, S = tostring(Vec)`))
	if strings.Contains(after, "\nd,") {
		t.Error(".delete records left the deleted row")
	}
	for _, line := range strings.Split(before, "\n") {
		if strings.HasPrefix(line, "d,") {
			continue
		}
		if !strings.Contains(after, line) {
			t.Errorf("row changed by maintenance: %q", line)
		}
	}

	// Converting rows already stored is an explicit choice.
	diskExec(t, eng, `.compact table V with (vectors=vector16)`)
	tbl = diskQuery(t, eng, `V | where Id == "a" | project P = substring(tostring(Vec), 0, 10)`)
	expectCell(t, tbl, 0, 0, "kql.vec16:")
	expectCell(t, diskQuery(t, eng, `V | where Id == "c" | project P = tostring(Vec)`), 0, 0, `{"k":1}`)

	tbl = diskQuery(t, eng, `.show column V.Vec policy encoding`)
	expectCell(t, tbl, 0, 2, `{"EncodingPolicyType":"Vector16"}`)
	expectRows(t, diskQuery(t, eng, `.show table V policy encoding`), 1)

	// type='Null' returns the column to the default form.
	diskExec(t, eng, `.alter column V.Vec policy encoding type='Null'`)
	diskExec(t, eng, `.set-or-append V <| datatable(Id:string, Vec:dynamic, N:long) ["e", dynamic([1.0, 2.0, 3.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0]), 5]`)
	tbl = diskQuery(t, eng, `V | where Id == "e" | project P = substring(tostring(Vec), 0, 10)`)
	if s, _ := tbl.Rows[0][0].(string); strings.HasPrefix(s, vector16Prefix) {
		t.Errorf("written after reset as %v", s)
	}
	expectRows(t, diskQuery(t, eng, `.show table V policy encoding`), 0)

	// With no column under the policy, the conversion is refused.
	diskQueryError(t, eng, `.compact table V with (vectors=vector16)`)

	diskQueryError(t, eng, `.alter column V.N policy encoding type='Vector16'`)
	diskQueryError(t, eng, `.alter column V.Vec policy encoding type='BigObject'`)
	diskQueryError(t, eng, `.alter column V.Missing policy encoding type='Vector16'`)
}

func TestEncodingPolicyIsWrite(t *testing.T) {
	for q, want := range map[string]bool{
		`.alter column V.Vec policy encoding type='Vector16'`: true,
		`.show column V.Vec policy encoding`:                  false,
		`.show table V policy encoding`:                       false,
	} {
		st, err := parser.Parse(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got := parser.IsWrite(st); got != want {
			t.Errorf("%s: IsWrite = %v, want %v", q, got, want)
		}
	}
}
