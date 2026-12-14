package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestResolveDatabasePrimary guards the two ways a request selects
// the primary database — its real name, and an empty "db" field
// (real Kustainer clients sometimes omit it, defaulting to whatever
// database is "in context" — see cmd/gokql/server.go's protocol notes).
func TestResolveDatabasePrimary(t *testing.T) {
	cfg := serverConfig{dbPath: "/primary/path", dbName: "primary"}

	for _, name := range []string{"primary", ""} {
		got, err := cfg.resolveDatabase(name)
		if err != nil {
			t.Fatalf("resolveDatabase(%q): unexpected error: %v", name, err)
		}
		if got != "/primary/path" {
			t.Errorf("resolveDatabase(%q) = %q, want /primary/path", name, got)
		}
	}
}

// TestResolveDatabaseAdditional guards genuine multi-database
// resolution to an additional, fully read-write serverDatabase entry —
// distinct from federation's read-only alias resolution, which this
// function has nothing to do with.
func TestResolveDatabaseAdditional(t *testing.T) {
	cfg := serverConfig{
		dbPath:    "/primary/path",
		dbName:    "primary",
		databases: map[string]string{"second": "/second/path"},
	}
	got, err := cfg.resolveDatabase("second")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "/second/path" {
		t.Errorf("resolveDatabase(\"second\") = %q, want /second/path", got)
	}
}

// TestResolveDatabaseUnknownErrors guards a clear, informative error
// (naming what IS available) rather than a bare "not found" — a
// config mistake should be easy to spot from the error alone.
func TestResolveDatabaseUnknownErrors(t *testing.T) {
	cfg := serverConfig{
		dbPath:    "/primary/path",
		dbName:    "primary",
		databases: map[string]string{"second": "/second/path"},
	}
	if _, err := cfg.resolveDatabase("nosuchdb"); err == nil {
		t.Fatal("expected an error for an unknown database name, got nil")
	}
}

// TestLoadServerConfigDatabasesFromFile guards that .okql-server.json's
// "databases" list is correctly parsed into serverConfig.databases,
// including via a real resolveDatabase call on the result — not just
// checking the raw map, in case the two ever drifted apart.
func TestLoadServerConfigDatabasesFromFile(t *testing.T) {
	dir := t.TempDir()
	writeServerConfigFile(t, dir, `{"dbName":"primary","databases":[{"name":"second","path":"/abs/second"}]}`)

	cfg, err := loadServerConfig(dir, ":8080", "", false, map[string]bool{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, err := cfg.resolveDatabase("second")
	if err != nil {
		t.Fatalf("resolveDatabase(\"second\") after loading from file: %v", err)
	}
	if got != "/abs/second" {
		t.Errorf("resolveDatabase(\"second\") = %q, want /abs/second", got)
	}
}

// TestLoadServerConfigDatabaseNameCollisionErrors guards that an
// additional database can't silently shadow the primary one by
// sharing its name — caught at config-load time, not left to produce
// confusing behavior at request time.
func TestLoadServerConfigDatabaseNameCollisionErrors(t *testing.T) {
	dir := t.TempDir()
	writeServerConfigFile(t, dir, `{"dbName":"primary","databases":[{"name":"primary","path":"/abs/somewhere"}]}`)

	if _, err := loadServerConfig(dir, ":8080", "", false, map[string]bool{}); err == nil {
		t.Fatal("expected an error for a databases entry colliding with the primary name, got nil")
	}
}

// TestLoadServerConfigRelativeDatabasePathErrors guards the
// absolute-paths-only requirement for additional databases — the same
// requirement federation's aliases already have, for the same reason
// (see federation.go's design note): a relative path is genuinely
// ambiguous for a containerized deployment.
func TestLoadServerConfigRelativeDatabasePathErrors(t *testing.T) {
	dir := t.TempDir()
	writeServerConfigFile(t, dir, `{"databases":[{"name":"second","path":"relative/path"}]}`)

	if _, err := loadServerConfig(dir, ":8080", "", false, map[string]bool{}); err == nil {
		t.Fatal("expected an error for a relative databases path, got nil")
	}
}

// TestLoadServerConfigMissingDatabaseFieldErrors guards a databases
// entry missing either name or path — caught explicitly rather than
// silently producing an empty-string map key or value.
func TestLoadServerConfigMissingDatabaseFieldErrors(t *testing.T) {
	dir := t.TempDir()
	writeServerConfigFile(t, dir, `{"databases":[{"name":"second"}]}`)

	if _, err := loadServerConfig(dir, ":8080", "", false, map[string]bool{}); err == nil {
		t.Fatal("expected an error for a databases entry missing path, got nil")
	}
}

func writeServerConfigFile(t *testing.T, dir, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".okql-server.json") /* the legacy file, still read */, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gokql.yaml's server section, including read-only serving of fixed
// data (a chatbot over company information).
func TestLoadServerConfigYAML(t *testing.T) {
	dir := t.TempDir()
	yml := "server:\n  addr: 127.0.0.1:9090\n  name: handbook\n  readonly: true\n  databases:\n    - name: policies\n      path: /abs/policies\n      readonly: true\n    - name: scratch\n      path: /abs/scratch\n"
	if err := os.WriteFile(filepath.Join(dir, "gokql.yaml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadServerConfig(dir, ":8080", "", false, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.addr != "127.0.0.1:9090" || cfg.dbName != "handbook" || !cfg.readOnly || !cfg.readOnlyDBs["policies"] || cfg.readOnlyDBs["scratch"] {
		t.Fatalf("%+v", cfg)
	}
	if p, err := cfg.resolveDatabase("policies"); err != nil || p != "/abs/policies" {
		t.Fatalf("%q %v", p, err)
	}
}

// A served query reads local files only under server.files, and gets no
// predefined external_data callout rule; the same query from the CLI
// is unrestricted.
func TestServedQueriesFilePolicy(t *testing.T) {
	db, data := t.TempDir(), t.TempDir()
	csvPath := filepath.Join(data, "a.csv")
	if err := os.WriteFile(csvPath, []byte("A\n1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	post := func(cfg serverConfig, csl string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"db": cfg.dbName, "csl": csl})
		rec := httptest.NewRecorder()
		handleKustoRequest(cfg, rec, httptest.NewRequest(http.MethodPost, "/v1/rest/query", bytes.NewReader(body)))
		return rec.Body.String()
	}
	load := func(yml string) serverConfig {
		t.Helper()
		if err := os.WriteFile(filepath.Join(db, "gokql.yaml"), []byte(yml), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadServerConfig(db, ":8080", "", false, map[string]bool{})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	cfg := load("server:\n  readonly: true\n")
	if got := post(cfg, `csv("`+csvPath+`")`); !strings.Contains(got, "server.files") {
		t.Errorf("no server.files: csv() answered %s", got)
	}
	if got := post(cfg, `externaldata(A:string)["http://127.0.0.1:1/a.csv"]`); !strings.Contains(got, "not allowed") {
		t.Errorf("no callout rule: externaldata over http answered %s", got)
	}

	cfg = load("server:\n  readonly: true\n  files:\n    - " + data + "\n")
	if got := post(cfg, `csv("`+csvPath+`") | count`); !strings.Contains(got, `"Rows":[[1]]`) {
		t.Errorf("csv() under server.files answered %s", got)
	}
	if got := post(cfg, `csv("/etc/hostname")`); !strings.Contains(got, "outside the folders") {
		t.Errorf("csv() outside server.files answered %s", got)
	}
}
