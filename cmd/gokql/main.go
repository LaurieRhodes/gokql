// Command gokql is a KQL query processor for Vortex columnar databases.
//
// Usage:
//
//	gokql                             Interactive REPL, in-memory
//	gokql mydb.okql                   Interactive REPL, persistent database
//	gokql mydb.okql "Logs | take 5"   One-shot query
//	gokql "print 6 * 7"               One-shot query, in-memory
//	echo "query" | gokql mydb.okql    Pipe mode
//	gokql -e "query" -db mydb.okql    Legacy flag mode
package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"text/tabwriter"
	"time"
	_ "time/tzdata" // embed the IANA timezone database into the binary
	// so datetime_local_to_utc()/datetime_utc_to_local() (pkg/engine/
	// func_datetime.go) work regardless of whether the deployment
	// environment has /usr/share/zoneinfo or equivalent system tz
	// data available -- verified this matters (this dev environment
	// does have system zoneinfo present, so both work either way
	// here, but a container or minimal OS image often doesn't; this
	// import removes that external dependency entirely, a real
	// portability improvement, not just defensive boilerplate).

	"github.com/LaurieRhodes/gokql/pkg/arrowipc"
	"github.com/LaurieRhodes/gokql/pkg/catalog"
	"github.com/LaurieRhodes/gokql/pkg/config"
	"github.com/LaurieRhodes/gokql/pkg/engine"
	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

// version is set by release builds with -ldflags "-X main.version=<tag>".
var version = "0.3.0"

// buildInfo reports enough to answer "is this binary actually current"
// without needing to trust a claim from a different session/process —
// exactly the ambiguity that caused a real, live cross-session
// confusion once already (one session rebuilt okql; a different
// session, invoking a different binary on the same shared data
// directory, saw no change and reasonably concluded the rebuild never
// happened). -version previously printed a hand-maintained constant
// that never changed between builds, so it couldn't answer that
// question at all.
//
// Uses Go's automatic VCS build-info stamping (available since Go
// 1.18, via `go build`/`go install` — not `go run` — whenever the
// build happens inside a git repository), not a hand-passed -ldflags
// value. Deliberately: this means the existing, documented build
// command (`go install ./cmd/gokql`) is sufficient on its own — nobody
// needs to remember a longer command with extra flags for this
// information to be embedded correctly.
func buildInfo() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "build info unavailable (built without module/VCS info — go run, or GOFLAGS=-buildvcs=false)"
	}
	var revision, dirty, buildTime string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = " (dirty — uncommitted changes present at build time)"
			}
		case "vcs.time":
			buildTime = s.Value
		}
	}
	if revision == "" {
		return "build info present but no VCS revision recorded"
	}
	short := revision
	if len(short) > 12 {
		short = short[:12]
	}
	return fmt.Sprintf("commit %s%s, committed %s", short, dirty, buildTime)
}

// repl state
type replState struct {
	eng        *engine.Engine
	timer      bool
	mode       string // table, csv, json, jsonl, tsv, arrow, vortex
	output     io.Writer
	outputFile *os.File // non-nil if redirected to file
}

func main() {
	// --- Flag parsing (backward-compatible) ---
	dbFlag := flag.String("db", "", "Path to database directory (legacy)")
	execCmd := flag.String("e", "", "Execute a single command and exit")
	verbose := flag.Bool("v", false, "Verbose: show scan diagnostics")
	readOnly := flag.Bool("readonly", false, "Open database read-only")
	// Accepted for existing scripts; every database is discovered.
	_ = flag.Bool("discover", false, "No effect: every database is read from its extent files")
	modeFlag := flag.String("mode", "table", "Output mode: table, csv, json, jsonl, tsv, arrow (Apache Arrow IPC stream), vortex (a plain Vortex file)")
	noRC := flag.Bool("no-rc", false, "Don't load ~/.gokqlrc")
	showVersion := flag.Bool("version", false, "Print version and exit")
	serveFlag := flag.Bool("serve", false, "Network mode: serve -db over HTTP, speaking Kustainer's REST protocol (POST /v1/rest/query, /v1/rest/mgmt). Single database, no auth — see server.go's file-level doc comment before exposing beyond a trusted network.")
	serveAddr := flag.String("addr", "127.0.0.1:8080", "Address to listen on in -serve mode (default: this machine only; use :8080 for every interface)")
	dbNameFlag := flag.String("dbname", "", "Database name clients must send in -serve mode (defaults to -db's final path component)")
	writeConfig := flag.Bool("write-config", false, "Write gokql.yaml into -db: converted from the older .okql-*.json files if present, else a commented template; then exit")
	embedCheck := flag.Bool("embed-check", false, "Probe the configured embedding backend and report whether it is ready, then exit")
	embedSetup := flag.Bool("embed-setup", false, "Write a setup script for a local embedding backend, then exit. Writes only; gokql never downloads or runs anything itself")
	embedSetupPath := flag.String("embed-setup-path", "setup-embeddings.sh", "Where -embed-setup writes its script")
	embedEval := flag.String("embed-eval", "", "Run a retrieval-quality eval set (JSON) against -db and report recall@K, then exit")
	embedEvalTable := flag.String("embed-eval-table", "E", "Embeddings table used by -embed-eval")
	embedEvalChunks := flag.String("embed-eval-chunks", "Chunks | project Id, Text", "Subquery supplying Id and Text for -embed-eval's relevance matching")
	embedEvalMin := flag.Float64("embed-eval-min", 0.8, "Minimum recall@K for -embed-eval to exit 0")
	flag.Parse()

	// Operational embedding commands run before any database is
	// opened: a user with no backend has nothing to query yet, and
	// requiring -db just to diagnose one would be a poor first
	// experience.
	if *embedCheck {
		os.Exit(runEmbedCheck())
	}
	if *embedSetup {
		os.Exit(runEmbedSetup(*embedSetupPath))
	}

	if *showVersion {
		fmt.Printf("gokql v%s\n", version)
		fmt.Printf("build: %s\n", buildInfo())
		return
	}

	if *writeConfig {
		os.Exit(runWriteConfig(*dbFlag, flag.Args()))
	}

	// --- Resolve database path and query from positional args ---
	args := flag.Args()
	var dbPath, query string

	if *dbFlag != "" {
		dbPath = *dbFlag
	}
	if *execCmd != "" {
		query = *execCmd
	}

	// Positional argument resolution
	switch len(args) {
	case 1:
		if looksLikePath(args[0]) {
			dbPath = args[0]
		} else {
			query = args[0]
		}
	case 2:
		dbPath = args[0]
		query = args[1]
	}

	// --- Network mode: serve -db over HTTP(S) and never reach the CLI
	// paths below at all. Checked here, right after dbPath/query are
	// resolved but before the single, long-lived catalog this CLI
	// normally opens once — server mode deliberately does NOT open one
	// here, since it reopens a fresh catalog per request instead (see
	// server.go's file-level doc comment for why).
	if *serveFlag {
		if dbPath == "" {
			fmt.Fprintln(os.Stderr, "Error: -serve requires -db <path>")
			os.Exit(1)
		}
		// Which flags the user actually typed, not just which ended up
		// non-zero — loadServerConfig needs this to know whether a CLI
		// flag should override a real gokql.yaml setting, or
		// whether it's just sitting at its own unrelated default.
		explicit := make(map[string]bool)
		flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

		cfg, err := loadServerConfig(dbPath, *serveAddr, *dbNameFlag, *verbose, explicit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		cfg.readOnly = cfg.readOnly || *readOnly
		if err := runServer(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// --- Open catalog ---
	var cat *catalog.Catalog
	var err error

	if dbPath != "" {
		if *readOnly {
			// Check exists first
			if _, err := os.Stat(dbPath); os.IsNotExist(err) {
				fmt.Fprintf(os.Stderr, "Error: database %q does not exist (readonly mode)\n", dbPath)
				os.Exit(1)
			}
		}
		cat, err = openCatalog(dbPath, *verbose)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error opening database: %v\n", err)
			os.Exit(1)
		}
	} else {
		cat = catalog.NewMemory()
	}

	eng := engine.New(cat)
	eng.Verbose = *verbose
	eng.ReadOnly = *readOnly

	// -embed-eval needs a database, so unlike -embed-check it runs
	// after the catalog is open rather than before.
	if *embedEval != "" {
		os.Exit(runEmbedEval(eng, *embedEval, *embedEvalTable, *embedEvalChunks, *embedEvalMin))
	}

	// Wait for any materialized-view maintenance this process's own
	// writes triggered before actually exiting via a normal return —
	// a goroutine spawned by triggerMaterializedViewMaintenance and
	// never waited on is simply killed mid-work when a short-lived CLI
	// process exits (see mv_maintenance.go's own doc comment). Covers
	// every NORMAL return path below (one-shot success, pipe-mode EOF,
	// REPL EOF) — does NOT cover os.Exit calls, which skip deferred
	// functions entirely; those are handled with an explicit call at
	// each such call site instead (see dispatch's .quit/.exit case).
	// A no-op if dbPath is empty (in-memory session — nothing to wait
	// on) or nothing was ever in flight.
	if dbPath != "" {
		defer engine.WaitForAllMaterializedViewMaintenance(dbPath)
	}

	st := &replState{
		eng:    eng,
		mode:   *modeFlag,
		output: os.Stdout,
	}
	// A memory session's extent files live in a temporary directory;
	// remove it on every exit path (.quit and errors call it too).
	defer st.closeCatalog()

	// --- One-shot mode ---
	if query != "" {
		if err := st.runCommand(query); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			st.closeCatalog()
			os.Exit(1)
		}
		return
	}

	// --- Pipe mode ---
	stat, _ := os.Stdin.Stat()
	if (stat.Mode() & os.ModeCharDevice) == 0 {
		// Statements may span lines (script.go). Any failed statement
		// makes the exit status 1; the others still run.
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: reading stdin: %v\n", err)
			os.Exit(1)
		}
		if reqs, single, ok := parseJSONRequests(data); ok {
			// main's defers close the catalog on return; os.Exit skips
			// them, so the failure path closes explicitly.
			if !st.runJSONRequests(reqs, single, st.output) {
				st.closeOutput()
				if dbPath != "" {
					engine.WaitForAllMaterializedViewMaintenance(dbPath)
				}
				st.closeCatalog()
				os.Exit(1)
			}
			return
		}
		failed := false
		for _, q := range scriptStatements(string(data)) {
			if err := st.dispatch(q); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				failed = true
			}
		}
		if failed {
			st.closeOutput()
			if dbPath != "" {
				engine.WaitForAllMaterializedViewMaintenance(dbPath)
			}
			os.Exit(1)
		}
		return
	}

	// --- Interactive REPL ---
	fmt.Printf("gokql v%s\n", version)
	if cat.IsMemory() {
		fmt.Println("Connected to a transient in-memory database.")
		fmt.Println("Use .open PATH to connect to a persistent database.")
	} else {
		tables := cat.ListTables()
		totalExtents := 0
		for _, t := range tables {
			if tbl := cat.GetTable(t); tbl != nil {
				totalExtents += len(tbl.Extents)
			}
		}
		fmt.Printf("Database: %s (%d tables, %d extents)\n", dbPath, len(tables), totalExtents)
	}
	fmt.Println("Type .help for commands, .quit to exit")
	fmt.Println()

	// Load RC file
	if !*noRC {
		st.loadRC()
	}

	reader := bufio.NewReader(os.Stdin)
	var multiLine strings.Builder
	inMultiLine := false

	for {
		if inMultiLine {
			fmt.Print("   ... ")
		} else {
			fmt.Print("gokql> ")
		}

		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				fmt.Println()
			}
			st.closeOutput()
			return
		}

		line = strings.TrimRight(line, "\r\n")

		// Multi-line input for .ingest inline
		if inMultiLine {
			if line == "" {
				cmd := multiLine.String()
				multiLine.Reset()
				inMultiLine = false
				if err := st.runCommand(cmd); err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				}
				continue
			}
			multiLine.WriteString("\n")
			multiLine.WriteString(line)
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		// Check for multi-line ingest (must be checked before dispatch)
		lower := strings.ToLower(trimmed)

		// Graceful REPL exit
		if lower == ".quit" || lower == ".exit" || lower == "exit" || lower == "quit" {
			fmt.Println("Bye.")
			st.closeOutput()
			return
		}

		if strings.Contains(trimmed, "<|") &&
			strings.HasPrefix(lower, ".ingest inline") {
			multiLine.WriteString(trimmed)
			inMultiLine = true
			continue
		}

		if err := st.dispatch(trimmed); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
	}
}

// --- Command dispatch ---

// dispatch routes dot commands and KQL queries. Works in both REPL and pipe mode.
func (st *replState) dispatch(input string) error {
	lower := strings.ToLower(input)
	switch {
	case lower == ".quit" || lower == ".exit" || lower == "exit" || lower == "quit":
		// os.Exit skips deferred functions entirely — main()'s own
		// defer (which covers every NORMAL return path) never runs
		// here, so this exact same wait needs its own explicit call
		// at this specific exit point too. dbPath's own emptiness
		// check isn't available here (a REPL-mode-only path, an
		// in-memory session has no path to wait on and
		// WaitForAllMaterializedViewMaintenance("") is simply a no-op
		// against an empty prefix anyway).
		engine.WaitForAllMaterializedViewMaintenance(st.eng.Catalog.DatabasePath())
		st.closeCatalog()
		os.Exit(0)
	case lower == ".help" || lower == "help":
		st.printHelp()
		return nil
	case lower == ".version":
		fmt.Fprintf(st.output, "gokql v%s\n", version)
		return nil
	case strings.HasPrefix(lower, ".timer"):
		st.handleTimer(input)
		return nil
	case strings.HasPrefix(lower, ".mode"):
		st.handleMode(input)
		return nil
	case strings.HasPrefix(lower, ".output"):
		st.handleOutput(input)
		return nil
	case strings.HasPrefix(lower, ".read "):
		st.handleRead(input)
		return nil
	case strings.HasPrefix(lower, ".open"):
		st.handleOpen(input)
		return nil
	case strings.HasPrefix(lower, ".schema"):
		st.handleSchema(input)
		return nil
	}
	return st.runCommand(input)
}

// --- Command execution ---

func (st *replState) runCommand(input string) error {
	start := time.Now()

	stmt, err := parser.Parse(input)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}

	defer st.interruptible()()
	results, err := st.eng.ExecuteAll(stmt)
	if err != nil {
		return err
	}

	elapsed := time.Since(start)

	switch len(results) {
	case 0:
		fmt.Fprintln(st.output, "OK")
	case 1:
		st.printResult(results[0])
	default:
		if st.mode == "arrow" || st.mode == "vortex" {
			return fmt.Errorf("-mode %s writes one table; this query returns %d (fork/facet): use -mode json", st.mode, len(results))
		}
		// fork / facet: each table under its name, blank-line separated
		for i, r := range results {
			if i > 0 {
				fmt.Fprintln(st.output)
			}
			fmt.Fprintf(st.output, "[%s]\n", r.Name)
			st.printResult(r)
		}
	}

	if st.timer {
		fmt.Fprintf(os.Stderr, "Elapsed: %v\n", elapsed.Round(time.Microsecond))
	}
	return nil
}

// --- Output rendering ---

func (st *replState) printResult(t *types.Table) {
	switch st.mode {
	case "csv":
		st.printCSV(t, ",")
	case "tsv":
		st.printCSV(t, "\t")
	case "json":
		st.printJSON(t)
	case "jsonl":
		st.printJSONL(t)
	case "arrow":
		if err := arrowipc.Write(st.output, t); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
	case "vortex":
		if err := engine.WritePortableVortex(st.output, t); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
	default:
		st.printTable(t)
	}
}

func (st *replState) printTable(t *types.Table) {
	if len(t.Schema.Columns) == 0 {
		return
	}

	w := tabwriter.NewWriter(st.output, 0, 0, 2, ' ', 0)

	// Header
	headers := make([]string, len(t.Schema.Columns))
	for i, col := range t.Schema.Columns {
		headers[i] = col.Name
	}
	fmt.Fprintln(w, strings.Join(headers, "\t"))

	// Separator
	seps := make([]string, len(t.Schema.Columns))
	for i, col := range t.Schema.Columns {
		seps[i] = strings.Repeat("─", maxInt(len(col.Name), 4))
	}
	fmt.Fprintln(w, strings.Join(seps, "\t"))

	// Rows
	for _, row := range t.Rows {
		cells := make([]string, len(t.Schema.Columns))
		for i, col := range t.Schema.Columns {
			if i < len(row) {
				cells[i] = types.FormatValue(row[i], col.Type)
			}
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}

	w.Flush()
	fmt.Fprintf(st.output, "(%d rows)\n\n", len(t.Rows))
}

func (st *replState) printCSV(t *types.Table, sep string) {
	// Header
	headers := make([]string, len(t.Schema.Columns))
	for i, col := range t.Schema.Columns {
		headers[i] = col.Name
	}
	fmt.Fprintln(st.output, strings.Join(headers, sep))

	// Rows
	for _, row := range t.Rows {
		cells := make([]string, len(t.Schema.Columns))
		for i, col := range t.Schema.Columns {
			if i < len(row) {
				v := types.FormatValue(row[i], col.Type)
				// Quote fields containing separator or quotes
				if strings.ContainsAny(v, sep+"\"\n") {
					v = "\"" + strings.ReplaceAll(v, "\"", "\"\"") + "\""
				}
				cells[i] = v
			}
		}
		fmt.Fprintln(st.output, strings.Join(cells, sep))
	}
}

func (st *replState) printJSON(t *types.Table) {
	var b bytes.Buffer
	if len(t.Rows) == 0 {
		b.WriteString("[]\n")
	} else {
		b.WriteString("[\n")
		for i, row := range t.Rows {
			b.WriteString("  ")
			appendJSONRow(&b, t.Schema.Columns, row)
			if i < len(t.Rows)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		b.WriteString("]\n")
	}
	_, _ = st.output.Write(b.Bytes())
}

func (st *replState) printJSONL(t *types.Table) {
	var b bytes.Buffer
	for _, row := range t.Rows {
		b.Reset()
		appendJSONRow(&b, t.Schema.Columns, row)
		b.WriteByte('\n')
		_, _ = st.output.Write(b.Bytes())
	}
}

// --- Dot command handlers ---

func (st *replState) handleTimer(input string) {
	parts := strings.Fields(input)
	if len(parts) < 2 {
		if st.timer {
			fmt.Fprintln(st.output, "Timer: on")
		} else {
			fmt.Fprintln(st.output, "Timer: off")
		}
		return
	}
	switch strings.ToLower(parts[1]) {
	case "on":
		st.timer = true
		fmt.Fprintln(st.output, "Timer: on")
	case "off":
		st.timer = false
		fmt.Fprintln(st.output, "Timer: off")
	default:
		fmt.Fprintf(os.Stderr, "Usage: .timer [on|off]\n")
	}
}

func (st *replState) handleMode(input string) {
	parts := strings.Fields(input)
	if len(parts) < 2 {
		fmt.Fprintf(st.output, "Mode: %s\n", st.mode)
		return
	}
	mode := strings.ToLower(parts[1])
	switch mode {
	case "table", "csv", "json", "jsonl", "tsv", "arrow", "vortex":
		st.mode = mode
		fmt.Fprintf(st.output, "Mode: %s\n", st.mode)
	default:
		fmt.Fprintf(os.Stderr, "Unknown mode %q. Options: table, csv, json, jsonl, tsv, arrow, vortex\n", mode)
	}
}

func (st *replState) handleOutput(input string) {
	parts := strings.Fields(input)
	if len(parts) < 2 || parts[1] == "-" {
		st.closeOutput()
		st.output = os.Stdout
		st.outputFile = nil
		fmt.Println("Output: stdout")
		return
	}
	path := strings.TrimSpace(strings.TrimPrefix(input, ".output"))
	f, err := os.Create(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return
	}
	st.closeOutput()
	st.outputFile = f
	st.output = f
	fmt.Printf("Output: %s\n", path)
}

func (st *replState) handleRead(input string) {
	path := strings.TrimSpace(strings.TrimPrefix(input, ".read "))
	if path == "" {
		fmt.Fprintf(os.Stderr, "Usage: .read FILE\n")
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return
	}
	for _, q := range scriptStatements(string(data)) {
		if err := st.dispatch(q); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
	}
}

// interruptible makes Ctrl-C during one command cancel the engine's
// context, which long bulk operations (.embed-into) check between
// commits, so they stop with their committed work reported instead of
// the process dying mid-batch. The first Ctrl-C also restores the
// default handler, so a second one terminates as before: a command
// that never checks the context stays interruptible. The returned
// func ends the command's scope.
func (st *replState) interruptible() func() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	prev := st.eng.Ctx
	st.eng.Ctx = ctx
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			select {
			case <-done:
				return // the command ended; stop() cancelled ctx
			default:
			}
			stop()
			fmt.Fprintln(os.Stderr, "\ninterrupt: cancelling; press Ctrl-C again to quit")
		case <-done:
		}
	}()
	return func() {
		close(done)
		stop()
		st.eng.Ctx = prev
	}
}

// closeCatalog releases the session's catalog (a memory catalog's
// temporary directory).
func (st *replState) closeCatalog() {
	if st.eng != nil && st.eng.Catalog != nil {
		st.eng.Catalog.Close()
	}
}

func (st *replState) handleOpen(input string) {
	parts := strings.Fields(input)
	if len(parts) < 2 {
		// Re-open as in-memory
		cat := catalog.NewMemory()
		st.closeCatalog()
		st.eng = engine.New(cat)
		fmt.Fprintln(st.output, "Connected to a transient in-memory database.")
		return
	}

	path := parts[len(parts)-1]
	cat, err := openCatalog(path, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return
	}
	st.closeCatalog()
	st.eng = engine.New(cat)
	tables := cat.ListTables()
	fmt.Fprintf(st.output, "Database: %s (%d tables)\n", path, len(tables))
}

func (st *replState) handleSchema(input string) {
	parts := strings.Fields(input)
	if len(parts) < 2 {
		// Show all tables
		tables := st.eng.Catalog.ListTables()
		if len(tables) == 0 {
			fmt.Fprintln(st.output, "No tables.")
			return
		}
		for _, name := range tables {
			tbl := st.eng.Catalog.GetTable(name)
			if tbl == nil {
				continue
			}
			fmt.Fprintf(st.output, "%s (", name)
			for i, col := range tbl.Schema.Columns {
				if i > 0 {
					fmt.Fprint(st.output, ", ")
				}
				fmt.Fprintf(st.output, "%s: %s", col.Name, col.Type)
			}
			fmt.Fprintln(st.output, ")")
		}
		return
	}
	name := parts[1]
	tbl := st.eng.Catalog.GetTable(name)
	if tbl == nil {
		fmt.Fprintf(os.Stderr, "Table %q not found\n", name)
		return
	}
	w := tabwriter.NewWriter(st.output, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "Column\tType")
	fmt.Fprintln(w, "──────\t────")
	for _, col := range tbl.Schema.Columns {
		fmt.Fprintf(w, "%s\t%s\n", col.Name, col.Type)
	}
	w.Flush()
}

func (st *replState) closeOutput() {
	if st.outputFile != nil {
		st.outputFile.Close()
	}
}

func (st *replState) loadRC() {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	// ~/.gokqlrc; ~/.okqlrc is the older name
	data, err := os.ReadFile(filepath.Join(home, ".gokqlrc"))
	if os.IsNotExist(err) {
		data, err = os.ReadFile(filepath.Join(home, ".okqlrc"))
	}
	if err != nil {
		return // No RC file — fine
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		// Only process dot commands from RC (not queries)
		if strings.HasPrefix(line, ".") {
			lower := strings.ToLower(line)
			switch {
			case strings.HasPrefix(lower, ".timer"):
				st.handleTimer(line)
			case strings.HasPrefix(lower, ".mode"):
				st.handleMode(line)
			}
		}
	}
}

// --- Help ---

func (st *replState) printHelp() {
	fmt.Fprint(st.output, `
Queries:
  TableName                              Select all rows
  TableName | where Col > 5              Filter rows
  TableName | project Col1, Col2         Select columns
  TableName | extend NewCol = expr       Add computed column
  TableName | take 10                    First N rows
  TableName | count                      Count rows
  TableName | distinct Col1, Col2        Unique values
  TableName | order by Col desc          Sort rows
  TableName | top 5 by Col               Top N by column
  TableName | summarize count() by Col   Aggregate
  print Expr1, Expr2                     Evaluate expressions

File queries:
  csv("file.csv") | where Col > 5       Query CSV file directly
  csv("file.csv") | getschema            Inspect CSV schema
  json("file.json") | take 10            Query JSON array file
  ndjson("file.jsonl") | count           Query newline-delimited JSON
  parquet("file.parquet") | take 10      Query Apache Parquet file
  arrow("file.arrow") | take 10          Query Apache Arrow IPC file

Management:
  .create table T (Col1: type, ...)      Create table
  .create-merge table T (Col1: type)     Create or add columns
  .drop table T                          Drop table
  .drop extent <id>                      Drop single extent
  .show tables                           List all tables
  .show table T extents                  Show extents for table
  .show database                         Database info
  .ingest csv into table T from "f"      Ingest CSV file
  .ingest inline into table T <| data    Ingest CSV data

REPL commands:
  .open [PATH]                           Switch database (no arg = in-memory)
  .schema [TABLE]                        Show table schema(s)
  .timer [on|off]                        Show query execution time
  .mode [table|csv|json|jsonl|tsv|arrow|vortex] Output format
  .output [FILE|-]                       Redirect output to file
  .read FILE                             Execute KQL script file
  .version                               Show version
  .help                                  This help
  .quit                                  Exit

Types: string, long, int, real, bool, datetime, guid, dynamic
`)
	fmt.Fprintln(st.output)
}

// --- Helpers ---

// looksLikePath returns true if the argument appears to be a file/directory path
// rather than a KQL query.
func looksLikePath(s string) bool {
	lower := strings.ToLower(s)

	// Query indicators take priority — these are never paths
	if strings.Contains(s, "|") {
		return false
	}
	for _, prefix := range []string{"csv(", "json(", "ndjson(", "parquet(", "vortex(", "arrow(", "print ", "union "} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	// Management commands are not paths
	if strings.HasPrefix(lower, ".create") || strings.HasPrefix(lower, ".show") ||
		strings.HasPrefix(lower, ".drop") || strings.HasPrefix(lower, ".ingest") ||
		strings.HasPrefix(lower, ".help") || strings.HasPrefix(lower, ".open") ||
		strings.HasPrefix(lower, ".timer") || strings.HasPrefix(lower, ".mode") {
		return false
	}

	// Now check path indicators
	if strings.ContainsAny(s, "/\\") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(s))
	switch ext {
	case ".vortex", ".okql", ".db", ".duckdb":
		return true
	}
	// Starts with . (relative path like ./mydb)
	if strings.HasPrefix(s, ".") {
		return true
	}
	return false
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// openCatalog opens a database directory from its extent files. A
// catalog.json left by an older version is not read; tables it alone
// defined (created but never written) do not appear, so say so.
func openCatalog(dbPath string, verbose bool) (*catalog.Catalog, error) {
	cat, err := catalog.Open(dbPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dbPath, "catalog.json")); err == nil {
		fmt.Fprintf(os.Stderr, "[catalog] %s: catalog.json is not read; tables are taken from extent files only\n", dbPath)
	}
	if verbose {
		fmt.Fprintf(os.Stderr, "[catalog] %d tables from extent footers\n", len(cat.Database.Tables))
	}
	return cat, nil
}

// runWriteConfig implements -write-config.
func runWriteConfig(dbPath string, args []string) int {
	if dbPath == "" && len(args) == 1 {
		dbPath = args[0]
	}
	if dbPath == "" {
		fmt.Fprintln(os.Stderr, "Error: -write-config needs -db DIR")
		return 1
	}
	target := filepath.Join(dbPath, config.FileName)
	if _, err := os.Stat(target); err == nil {
		fmt.Fprintf(os.Stderr, "Error: %s already exists\n", target)
		return 1
	}
	f, err := config.Load(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	data := []byte(config.Template)
	if f.Legacy {
		if data, err = f.Marshal(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
	}
	if err := os.MkdirAll(dbPath, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	if f.Legacy {
		fmt.Printf("Wrote %s from the older JSON files; delete .okql-federation.json and .okql-server.json once you have checked it.\n", target)
	} else {
		fmt.Printf("Wrote %s (a commented template).\n", target)
	}
	return 0
}
