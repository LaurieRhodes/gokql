package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A served query may read local files only under FileRoots, and none
// when no roots are listed; from the CLI (Serving false) nothing
// changes.
func TestServedFileReads(t *testing.T) {
	allowed, outside := t.TempDir(), t.TempDir()
	in := filepath.Join(allowed, "in.csv")
	out := filepath.Join(outside, "out.csv")
	for _, p := range []string{in, out} {
		if err := os.WriteFile(p, []byte("A,B\n1,x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(allowed, "link.csv")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}

	eng := discoverEngine(t, t.TempDir())

	// CLI: unrestricted.
	expectRowsQ := func(q string) {
		t.Helper()
		if n := len(diskQuery(t, eng, q).Rows); n != 1 {
			t.Fatalf("%s: %d rows, want 1", q, n)
		}
	}
	expectRowsQ(`csv("` + out + `")`)

	// Served, no roots: every file source refused.
	eng.Serving = true
	for _, q := range []string{
		`csv("` + in + `")`,
		`json("` + in + `")`,
		`externaldata(A:long, B:string)["` + in + `"] with (format="csv", ignoreFirstRecord=true)`,
		`evaluate infer_storage_schema(dynamic({"StorageContainers": ["` + allowed + `"], "DataFormat": "csv"}))`,
	} {
		msg := execErr(t, eng, q)
		if !strings.Contains(msg, "server.files") {
			t.Errorf("%s: error %q does not point to server.files", q, msg)
		}
	}

	// Served, with a root: inside allowed; outside and a link leading
	// outside refused.
	eng.FileRoots = []string{allowed}
	expectRowsQ(`csv("` + in + `")`)
	expectRowsQ(`externaldata(A:long, B:string)["` + in + `"] with (format="csv", ignoreFirstRecord=true)`)
	for _, p := range []string{out, link, filepath.Join(allowed, "..", filepath.Base(outside), "out.csv")} {
		if msg := execErr(t, eng, `csv("`+p+`")`); !strings.Contains(msg, "outside the folders") {
			t.Errorf("csv(%q): error %q, want outside-the-folders refusal", p, msg)
		}
	}
}

// externaldata over http needs an allowing callout rule when served:
// ADX's predefined allow-all rule applies only outside serving.
func TestServedExternalDataNeedsCalloutRule(t *testing.T) {
	eng := discoverEngine(t, t.TempDir())
	eng.Serving = true
	msg := execErr(t, eng, `externaldata(A:string)["http://127.0.0.1:1/x.csv"] with (format="csv")`)
	if !strings.Contains(msg, "not allowed") || !strings.Contains(msg, "external_data") {
		t.Fatalf("served externaldata over http: error %q, want a missing-callout-rule refusal", msg)
	}
	if err := eng.checkCallout("external_data", "https://example.com/a.csv"); err == nil {
		t.Fatal("served engine allowed external_data with no configured rule")
	}
	eng.Serving = false
	if err := eng.checkCallout("external_data", "https://example.com/a.csv"); err != nil {
		t.Fatalf("CLI engine: predefined external_data rule should allow: %v", err)
	}
}

// Engines made for nested work (other databases, background tasks)
// keep the serving restrictions.
func TestServingInheritedByNestedEngines(t *testing.T) {
	eng := discoverEngine(t, t.TempDir())
	eng.Serving, eng.FileRoots = true, []string{"/srv/x"}
	bg := eng.forBackground()
	if !bg.Serving || len(bg.FileRoots) != 1 || bg.FileRoots[0] != "/srv/x" {
		t.Fatalf("forBackground dropped serving restrictions: %v %v", bg.Serving, bg.FileRoots)
	}
}
