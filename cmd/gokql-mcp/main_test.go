package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var gokqlBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gokql-mcp-test-")
	if err != nil {
		panic(err)
	}
	gokqlBin = filepath.Join(dir, "gokql")
	if out, err := exec.Command("go", "build", "-o", gokqlBin, "github.com/LaurieRhodes/gokql/cmd/gokql").CombinedOutput(); err != nil {
		panic("building gokql: " + err.Error() + "\n" + string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// setup makes one scope with a Tasks table and a config listing it as
// "bench" (writable) and "Locked" (read-only).
func setup(t *testing.T) *service {
	t.Helper()
	root := t.TempDir()
	scope := filepath.Join(root, "bench")
	if out, err := exec.Command(gokqlBin, "-db", scope, "-discover", "-e",
		".create table Tasks (Id: string, Title: string, N: long)").CombinedOutput(); err != nil {
		t.Fatalf("creating scope: %v %s", err, out)
	}
	cfg := filepath.Join(root, "gokql-mcp.yaml")
	yaml := "databases:\n  - name: bench\n    path: " + scope + "\n  - name: Locked\n    path: " + scope + "\n    readonly: true\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := newService(cfg, gokqlBin, 30*time.Second, 256)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(t *testing.T, s *service, scope string, csl interface{}, readonly bool) (string, bool, error) {
	t.Helper()
	raw, _ := json.Marshal(csl)
	return s.run(context.Background(), queryArgs{Scope: scope, Csl: raw, Readonly: readonly})
}

type entry struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error"`
	RowsAppended *int64 `json:"rowsAppended"`
	Tables       []struct {
		RowCount int              `json:"rowCount"`
		Rows     []map[string]any `json:"rows"`
	} `json:"tables"`
}

func entries(t *testing.T, out string) []entry {
	t.Helper()
	var many []entry
	if json.Unmarshal([]byte(out), &many) == nil {
		return many
	}
	var one entry
	if err := json.Unmarshal([]byte(out), &one); err != nil {
		t.Fatalf("reply is not JSON: %v\n%s", err, out)
	}
	return []entry{one}
}

func TestWriteThenRead(t *testing.T) {
	s := setup(t)
	out, isErr, err := call(t, s, "bench", []string{
		`.set-or-append Tasks <| datatable(Id:string, Title:string, N:long)["T-1", "Quote \"x\", (y); ᵃZürich-ĝ-H₂O", 1, "T-2", "b", 2]`,
		`Tasks | order by N asc`,
	}, false)
	if err != nil || isErr {
		t.Fatalf("call failed: %v %s", err, out)
	}
	e := entries(t, out)
	if e[0].RowsAppended == nil || *e[0].RowsAppended != 2 {
		t.Errorf("rowsAppended should be 2: %s", out)
	}
	if e[1].Tables[0].Rows[0]["Title"] != `Quote "x", (y); ᵃZürich-ĝ-H₂O` {
		t.Errorf("title not returned exactly: %s", out)
	}
}

func TestRefusals(t *testing.T) {
	s := setup(t)
	write := `.set-or-append Tasks <| datatable(Id:string, Title:string, N:long)["T-9", "r", 9]`
	cases := []struct {
		name, scope string
		csl         interface{}
		readonly    bool
		want        string
	}{
		{"bracket groups", "bench", `.set-or-append Tasks <| datatable(Id:string)["A"],["B"]`, false, "one [...] per row"},
		{"read-only entry", "locked", write, false, "read-only"},
		{"read-only request", "bench", write, true, "read-only"},
		{"unknown scope", "bench.bak", `print 1`, false, "scopes: Locked, bench"},
		{"empty csl", "bench", "  ", false, "empty"},
	}
	for _, c := range cases {
		out, isErr, err := call(t, s, c.scope, c.csl, c.readonly)
		text := out
		if err != nil {
			text = err.Error()
		}
		if !isErr || !strings.Contains(text, c.want) {
			t.Errorf("%s: want error containing %q, got isErr=%v %s", c.name, c.want, isErr, text)
		}
	}
	out, _, _ := call(t, s, "bench", `Tasks | count`, false)
	if entries(t, out)[0].Tables[0].Rows[0]["Count"] != float64(0) {
		t.Errorf("a refused write stored rows: %s", out)
	}
}

func TestBatchFailures(t *testing.T) {
	s := setup(t)
	out, isErr, err := call(t, s, "bench", []string{`print a = 1`, `Missing | count`}, false)
	if err != nil || isErr {
		t.Errorf("one failed command should not fail the call: %v %s", err, out)
	}
	if e := entries(t, out); !e[0].OK || e[1].OK {
		t.Errorf("entry ok flags wrong: %s", out)
	}
	if _, isErr, _ = call(t, s, "bench", []string{`Missing | count`, `Other | count`}, false); !isErr {
		t.Error("a call where every command failed should be an error")
	}
}

func TestConcurrentCalls(t *testing.T) {
	s := setup(t)
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, isErr, err := call(t, s, "bench", `Tasks | count`, false)
			if err != nil || isErr {
				errs <- out
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("concurrent call failed: %s", e)
	}
}

func TestConfigErrors(t *testing.T) {
	dir := t.TempDir()
	for name, yaml := range map[string]string{
		"relative path": "databases:\n  - name: a\n    path: scopes/a\n",
		"unknown field": "databases:\n  - name: a\n    path: /tmp\n    readOnly: true\n",
		"missing dir":   "databases:\n  - name: a\n    path: /no/such/dir\n",
		"empty":         "databases: []\n",
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".yaml")
		os.WriteFile(p, []byte(yaml), 0o644)
		if _, err := newService(p, gokqlBin, time.Second, 1); err == nil {
			t.Errorf("%s: config accepted", name)
		}
	}
}
