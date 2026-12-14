// Package engine executes KQL statements against the catalog and storage layer.
//
// The execution model:
//  1. Resolve table in catalog (or let-bound table)
//  2. Per-extent: scan with column projection + zone map filter pushdown
//  3. Apply remaining operators (where, extend, summarize, join, order, take)
//  4. Return result table
package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	vortex "github.com/LaurieRhodes/vortex-go"

	"github.com/LaurieRhodes/gokql/pkg/catalog"
	"github.com/LaurieRhodes/gokql/pkg/embed"
	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

// LetContext holds let-bound names during compound statement execution.
type LetContext struct {
	Scalars     map[string]types.Value         // Scalar let bindings: name → value
	ScalarTypes map[string]types.KQLType       // Scalar let bindings: name → KQL type, populated alongside Scalars (see executeCompound's own ScalarExpr case) — added 2026-08-18 to fix inferExprType's own inability to resolve a let-bound scalar's type (see LookupScalarType's own doc comment for the full story).
	Functions   map[string]*parser.FunctionDef // UDF let bindings: name → definition
	Tables      map[string]*types.Table        // Tabular let bindings: name → result table
	Views       map[string]bool                // Names bound by a view lambda; in scope for union wildcards
	Graphs      map[string]*Graph              // Graph-valued let bindings: let G = graph("M"); or let G = E | make-graph ...;

	// Parent is the enclosing scope's own LetContext, if any — nil for
	// a top-level context. Added 2026-08-17 to fix a real, live
	// lexical-scoping gap: executeCompound previously installed a
	// completely ISOLATED fresh context for every nested compound
	// statement (e.g. a stored function's tabular argument with its
	// own further `let` bindings, "(let y = 1; MyTable | where x >
	// y)"), with no way at all for that inner scope to see an
	// outer-scope name like MyTable — confirmed live via
	// TestLetBoundTableWithOwnLetsAsTabularArgument's own comment
	// (stored_functions_test.go), which had documented this as a
	// known, deliberately-unfixed limitation when the PrecomputedTable
	// fix (Sprint 12) closed the adjacent, simpler bug. Fixed via a
	// genuine parent-chain lookup (LookupScalar/LookupTable/
	// LookupFunction below) rather than a copy-down snapshot at
	// context-creation time — the chain stays live, so it also
	// correctly reflects any change to an outer binding made after
	// the inner context was created, which a one-time copy would not.
	Parent *LetContext
}

// LookupScalar checks this context's own Scalars map, falling back to
// the parent chain (if any) when the name isn't found locally — the
// standard lexical-scoping shadowing rule: an inner `let x = ...`
// shadows an outer one with the same name, but an outer binding
// remains visible to any inner scope that doesn't redeclare it.
func (ctx *LetContext) LookupScalar(name string) (types.Value, bool) {
	if ctx == nil {
		return nil, false
	}
	if v, ok := ctx.Scalars[name]; ok {
		return v, true
	}
	return ctx.Parent.LookupScalar(name)
}

// LookupScalarType is LookupScalar's own type-only counterpart, added
// 2026-08-18 to close a real, documented gap: inferExprType (eval.go)
// previously had no way at all to resolve a let-bound scalar's KQL
// type from a bare ColumnRef (only checked the row schema, defaulting
// to TypeString for anything not found there) — found live during the
// Sprint 15-adjacent LetContext lexical-scoping fix (commit bed111f):
// a tabular parameter with a declared column type (T:(v:long))
// rejected a `print v = <scalar let>` argument outright with
// "expected type long, argument has string".
//
// Deliberately does NOT infer the type from the raw types.Value stored
// in Scalars — that's genuinely ambiguous for an int64 (could be long,
// datetime, or timespan, all represented the same way internally; see
// applyPrint's own doc comment, operators.go, for a previously-found,
// real bug that exact ambiguity caused). Instead, ScalarTypes stores
// the type inferExprType itself already computed from the let
// binding's own EXPRESSION at bind time (executeCompound's own
// ScalarExpr case) — the same expression-based approach applyPrint,
// applyExtend, and applyProject already use for every other column,
// just captured once at let-evaluation time instead of recomputed
// per reference.
func (ctx *LetContext) LookupScalarType(name string) (types.KQLType, bool) {
	if ctx == nil {
		return types.TypeString, false
	}
	if t, ok := ctx.ScalarTypes[name]; ok {
		return t, true
	}
	return ctx.Parent.LookupScalarType(name)
}

// LookupTable is LookupScalar's own tabular-let counterpart.
func (ctx *LetContext) LookupTable(name string) (*types.Table, bool) {
	if ctx == nil {
		return nil, false
	}
	if t, ok := ctx.Tables[name]; ok {
		return t, true
	}
	return ctx.Parent.LookupTable(name)
}

// LookupGraph is LookupTable for graph-valued lets.
func (ctx *LetContext) LookupGraph(name string) (*Graph, bool) {
	if ctx == nil {
		return nil, false
	}
	if g, ok := ctx.Graphs[name]; ok {
		return g, true
	}
	return ctx.Parent.LookupGraph(name)
}

// ViewNames returns every view-lambda name visible from ctx, inner
// scopes first, without duplicates.
func (ctx *LetContext) ViewNames() []string {
	var out []string
	seen := map[string]bool{}
	for c := ctx; c != nil; c = c.Parent {
		for name := range c.Views {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// LookupFunction is LookupScalar's own UDF-let counterpart.
func (ctx *LetContext) LookupFunction(name string) (*parser.FunctionDef, bool) {
	if ctx == nil {
		return nil, false
	}
	if fn, ok := ctx.Functions[name]; ok {
		return fn, true
	}
	return ctx.Parent.LookupFunction(name)
}

// Engine is the query execution engine.
type Engine struct {
	// hostCluster / hostPrincipal: for an engine opened on another
	// database of a cluster, the cluster name and principal of the
	// query that opened it (cluster.go).
	hostCluster, hostPrincipal string
	// hostCallouts: the callout policy of the query that opened this
	// engine (callout.go); nil for a primary engine.
	hostCallouts *[]calloutRule
	Catalog      *catalog.Catalog

	// execDepth counts nested Execute calls; the outermost refreshes
	// the catalog from disk (catalog.Refresh) so a long-lived engine
	// sees other processes' commits, while one statement runs on one
	// consistent snapshot. Atomic because materialized-view
	// maintenance runs statements on background goroutines.
	execDepth atomic.Int32

	// dictRaw caches _Dictionaries grouped by table and column
	// (shareddict.go dictionaryEntries).
	dictRawMu     sync.Mutex
	dictRaw       *dictRawCache
	dictFilesSeen []string // _Dictionaries files when the caches were last validated

	// vecMemos caches parsed vector arguments per call site for the
	// statement being executed (func_vector.go); cleared when the
	// outermost Execute returns, so nothing outlives its query.
	vecMemos sync.Map

	// udfDepth guards user-function recursion (evalUserFunc);
	// stmtEmbedder is the statement-scoped embedding memo
	// (beginEmbedderScope). Per engine: the evaluator is threaded with
	// its engine, so concurrent engines share no evaluation state.
	udfDepth int
	// udfTypeDepth bounds inferExprType through user-function bodies.
	udfTypeDepth atomic.Int32
	// toScalarTypes caches toScalarType by *parser.ToScalarExpr.
	toScalarTypes sync.Map
	stmtEmbedder  embed.Embedder

	// pipelineSource is the source table name of the query whose
	// pipeline is running ($table for a piped search).
	pipelineSource string
	letContext     *LetContext // Active let bindings (set during compound execution)
	Verbose        bool

	// extraResults collects the result tables after the first that
	// fork and facet produce; ExecuteAll returns them.
	extraResults []*types.Table

	// queryNow is now() for the running query (ADX: one value per
	// query; set query_now overrides it); queryOptions holds the
	// query's set statements while it runs.
	queryNow     int64
	queryOptions map[string]string
	// binAuto is bin_auto's (size, at) from set query_bin_auto_size /
	// query_bin_auto_at; at is nil when unset.
	binAutoSize, binAutoAt parser.Expr

	// ExternalResolver is nil by default -- purely additive, zero
	// impact on this engine's own behavior unless a host application
	// sets it. Deliberately a field on Engine itself, NOT package-level
	// state: this codebase's own concurrency model allows multiple,
	// independent Engine instances to run truly concurrently (see
	// TestDiscoveryConcurrentIngestStress), and a shared, package-level
	// mutable reference for this would risk the exact class of bug this
	// engine already found and fixed three separate times in other
	// features this same session (activeEngine for toscalar(),
	// bindStoredFunctionArgs for scalar parameters, executeCompound's
	// own letContext) -- one goroutine's resolver call landing on a
	// DIFFERENT goroutine's Engine. A per-instance field avoids that
	// whole bug class by construction; each host-created Engine simply
	// carries its own, independent resolver. See
	// ExternalFunctionResolver's own doc comment for the full
	// motivation and contract.
	ExternalResolver ExternalFunctionResolver

	// ReadOnly refuses every write command (gokql -readonly).
	ReadOnly bool

	// Serving marks an engine answering a client over HTTP (gokql
	// -serve). Its queries may read local files only under FileRoots
	// (none when empty), and externaldata over http needs a callout
	// rule that allows it: the predefined allow-all rule does not apply.
	Serving bool
	// FileRoots are the folders a serving engine's file sources may
	// read (server.files).
	FileRoots []string

	// Embedder supplies vectors for embed_text() and .embed-into.
	// nil means "use the default" (GOKQL_EMBED, else Ollama at
	// EmbedEndpoint), so this is purely additive: an engine that sets
	// nothing behaves exactly as it did before this field existed.
	//
	// A per-instance field for the same reason ExternalResolver is one
	// -- see its comment above. The embedding backend is host
	// configuration, and a host running two engines against two
	// different models must not have one clobber the other.
	Embedder embed.Embedder

	// Ctx, when set by a host, makes long-running BULK operations
	// (.embed-into) cancellable. nil means context.Background().
	//
	// Not a substitute for threading a context through expression
	// evaluation, which is what the per-row scalar path would need.
	// This covers the bulk paths, which are the ones that can run for
	// minutes and previously could not be interrupted at all.
	Ctx context.Context

	// dictCache holds lazily-loaded shared dictionaries (see
	// shareddict.go), keyed by "table.column". aggregateExtent/
	// topNExtent/ScanExtent all run per-extent scans concurrently
	// (goroutines bounded by NumCPU), so this is guarded by
	// dictCacheMu rather than assumed single-threaded like the rest of
	// Engine.
	//
	// Cached once per Engine instance, on first access — SAME
	// staleness model as every other table in this catalog (a
	// long-lived Engine's view is captured at first touch and doesn't
	// auto-refresh from a DIFFERENT Engine's concurrent writes without
	// restarting; a known, already-accepted limitation elsewhere in
	// this codebase, not new here). This is deliberately weaker than
	// an earlier version of this cache, which re-validated against an
	// on-disk commit marker on every single access — cheap when
	// dictionaries were sidecar files (a few bytes to check), no
	// longer cheap now that _Dictionaries is a real table that would
	// need re-scanning to check. What's NOT weakened: SaveExtent's
	// post-write refresh of THIS engine's own cache (storage.go) is
	// still required, not optional — without it, a long-lived Engine
	// that writes more dictionary entries after already caching an
	// older snapshot (ingest, query, ingest more, query again, all on
	// one Engine — no concurrency involved at all) would resolve new
	// extents' codes against its own stale cache and panic on an
	// out-of-range code, a real bug this codebase already hit once.
	dictCache   map[string]*sharedDict
	dictCacheMu sync.RWMutex

	// chunkDicts memoises decoded per-extent dictionaries across the
	// chunks of a scan (see chunk_dict.go).
	chunkDicts *chunkDictCache

	// resolvingFunctions tracks stored-function names currently being
	// resolved in the CURRENT call chain (functions.go) — a simple
	// stack-as-set, checked before each resolution and popped after,
	// to detect A-calls-B-calls-A recursion. Real ADX explicitly
	// disallows function recursion (verified against its own .create
	// function docs, not assumed); text-substitution resolution makes
	// an unguarded cycle a genuine infinite-recursion risk here, not
	// just a real-ADX policy choice to replicate for conformance's own
	// sake. Not a sync.Map/mutex-guarded structure — deliberately,
	// since a single Engine value only ever resolves one call chain at
	// a time (this isn't shared across the concurrent per-extent scan
	// goroutines dictCache's comment describes; it's plain sequential
	// call-stack tracking within one query's execution).
	resolvingFunctions map[string]bool

	// graphResultDepth > 0 while a function body or let value is being
	// evaluated where a graph is an acceptable result: a pipeline that
	// ends in a graph then returns a placeholder table registered in
	// graphResults (see graph.go's wrapGraphResult).
	graphResultDepth int
	graphResults     map[*types.Table]*Graph
}

func New(cat *catalog.Catalog) *Engine {
	return &Engine{
		Catalog:            cat,
		dictCache:          make(map[string]*sharedDict),
		chunkDicts:         &chunkDictCache{},
		resolvingFunctions: make(map[string]bool),
	}
}

// forNested returns an engine over another catalog that evaluates as
// part of this engine's current statement (federation): same let
// bindings, embedding memo and host configuration. It runs on this
// statement's goroutine, so sharing is safe.
func (e *Engine) forNested(cat *catalog.Catalog) *Engine {
	n := e.forBackground()
	n.Catalog = cat
	n.letContext = e.letContext
	n.stmtEmbedder = e.stmtEmbedder
	n.udfDepth = e.udfDepth
	n.hostCluster, n.hostPrincipal = e.clusterName(), e.principal()
	rules := e.calloutRules()
	n.hostCallouts = &rules
	return n
}

// forBackground returns an engine sharing this one's catalog and host
// configuration but none of its per-statement evaluation state, for
// work that runs concurrently with this engine's next statement.
func (e *Engine) forBackground() *Engine {
	bg := New(e.Catalog)
	bg.Verbose = e.Verbose
	bg.ExternalResolver = e.ExternalResolver
	bg.Embedder = e.Embedder
	bg.Ctx = e.Ctx
	bg.Serving = e.Serving
	bg.FileRoots = e.FileRoots
	return bg
}

// getSharedDict returns the (lazily loaded, cached) shared dictionary
// for a table+column, used to resolve kql.dictref-encoded columns at
// read time. Cached once per Engine instance on first access — see
// the dictCache field comment for the staleness model this implies.
func (e *Engine) getSharedDict(table, column string) (*sharedDict, error) {
	key := table + "." + column

	e.dictCacheMu.RLock()
	sd, ok := e.dictCache[key]
	e.dictCacheMu.RUnlock()
	if ok {
		return sd, nil
	}

	e.dictCacheMu.Lock()
	defer e.dictCacheMu.Unlock()
	// Re-check under write lock: another goroutine may have already
	// populated this while we were waiting.
	if sd, ok := e.dictCache[key]; ok {
		return sd, nil
	}
	sd, err := loadTableDict(e, table, column)
	if err != nil {
		return nil, err
	}
	e.dictCache[key] = sd
	return sd, nil
}

// Execute runs a parsed statement and returns the result table (if any).
func (e *Engine) Execute(stmt parser.Statement) (*types.Table, error) {
	outer := e.execDepth.Load() == 0
	if outer && parser.IsWrite(stmt) {
		if e.ReadOnly {
			return nil, fmt.Errorf("the database is open read-only: write commands are refused")
		}
		if e.federation().ReadOnly {
			return nil, fmt.Errorf("the database is read-only (readonly: true in its %s): write commands are refused", federationConfigFileName)
		}
	}
	if outer {
		e.queryNow = time.Now().UTC().UnixNano()
		defer func() { e.queryNow, e.queryOptions, e.binAutoSize, e.binAutoAt = 0, nil, nil, nil }()
	}
	t, err := e.execute(stmt)
	if outer && err == nil {
		t = stringNullsToEmpty(e.truncateToOption(t))
	}
	return t, err
}

// nowNanos is now() for the running query.
func (e *Engine) nowNanos() int64 {
	if e != nil && e.queryNow != 0 {
		return e.queryNow
	}
	return time.Now().UTC().UnixNano()
}

// applyQueryOptions installs a query's set statements: query_now fixes
// now(); the bin_auto and truncation options are read where used.
func (e *Engine) applyQueryOptions(opts map[string]string) error {
	if len(opts) == 0 {
		return nil
	}
	e.queryOptions = opts
	for k, dst := range map[string]*parser.Expr{"query_bin_auto_size": &e.binAutoSize, "query_bin_auto_at": &e.binAutoAt} {
		if v, ok := opts[k]; ok {
			x, err := parser.ParseExpr(v)
			if err != nil {
				return fmt.Errorf("set %s: %w", k, err)
			}
			*dst = x
		}
	}
	if v, ok := opts["query_now"]; ok {
		val, err := e.evalOptionExpr(v)
		if err != nil {
			return fmt.Errorf("set query_now: %w", err)
		}
		e.queryNow = types.ToInt64(val)
	}
	return nil
}

// evalOptionExpr evaluates a set statement's value text.
func (e *Engine) evalOptionExpr(text string) (types.Value, error) {
	x, err := parser.ParseExpr(text)
	if err != nil {
		return nil, err
	}
	return evalExpr(e, x, &types.Schema{}, types.Row{})
}

// truncateToOption applies set query_take_max_records /
// truncationmaxrecords to a query result.
func (e *Engine) truncateToOption(t *types.Table) *types.Table {
	if t == nil || e.queryOptions == nil {
		return t
	}
	for _, k := range []string{"query_take_max_records", "truncationmaxrecords"} {
		if v, ok := e.queryOptions[k]; ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 && int64(len(t.Rows)) > n {
				c := *t
				c.Rows = t.Rows[:n]
				return &c
			}
		}
	}
	return t
}

// stringNullsToEmpty replaces null cells of string columns with "":
// a KQL string is never null (an unmatched outer-join key, a missing
// bag_unpack property, a failed extract all read as ""). Rows holding
// such a cell are copied, since result rows may be shared with cached
// tables.
func stringNullsToEmpty(t *types.Table) *types.Table {
	if t == nil {
		return nil
	}
	var strCols []int
	for i, c := range t.Schema.Columns {
		if c.Type == types.TypeString {
			strCols = append(strCols, i)
		}
	}
	if len(strCols) == 0 {
		return t
	}
	var rows []types.Row
	for ri, r := range t.Rows {
		var c types.Row
		for _, ci := range strCols {
			if ci < len(r) && r[ci] == nil {
				if c == nil {
					c = append(types.Row(nil), r...)
				}
				c[ci] = ""
			}
		}
		if c != nil {
			if rows == nil {
				rows = append([]types.Row(nil), t.Rows...)
			}
			rows[ri] = c
		}
	}
	if rows == nil {
		return t
	}
	out := *t
	out.Rows = rows
	return &out
}

func (e *Engine) execute(stmt parser.Statement) (*types.Table, error) {
	// Publish this engine's embedder to the ambient reference the
	// scalar embed_text() path reads, for the duration of this
	// statement. Same lockstep discipline as setLetContext, and same
	// defer-restore so an error path cannot leak one engine's backend
	// into another's next statement. Only meaningful when the host has
	// set one; an unconfigured engine leaves the ambient nil and
	// currentEmbedder() falls through to the default.
	// Install a statement-scoped memo in front of this engine's
	// backend. KQL evaluates scalar functions per row, so a CONSTANT
	// argument to embed_text() was issuing one HTTP request per row:
	// measured at 10 requests for a 10-row search, which scales to
	// 10,000 identical requests to embed one query string over a
	// 10,000-chunk corpus. The memo collapses that to one.
	//
	// Always installed and always restored, so no engine's backend
	// outlives its own statement. See activeEmbedding in embedder.go
	// for the contamination bug that made this unconditional.
	if e.execDepth.Add(1) == 1 && e.Catalog != nil {
		unlock := e.lockScope(stmt)
		defer unlock()
		if err := e.Catalog.Refresh(); err != nil {
			e.execDepth.Add(-1)
			return nil, fmt.Errorf("refresh catalog: %w", err)
		}
		e.revalidateDicts()
	}
	defer func() {
		if e.execDepth.Add(-1) == 0 {
			e.vecMemos.Range(func(k, _ any) bool {
				e.vecMemos.Delete(k)
				return true
			})
		}
	}()

	defer e.beginEmbedderScope()()

	switch s := stmt.(type) {
	case *parser.CompoundStatement:
		return e.executeCompound(s)
	case *parser.Query:
		return e.executeQuery(s)
	case *parser.CreateTableCmd:
		schema := e.withTimeReceivedColumn(s.Schema, s.NoTimeReceived)
		if err := e.Catalog.CreateTable(s.TableName, schema); err != nil {
			return nil, err
		}
		return nil, e.persistDiscoverySchema(s.TableName, schema)
	case *parser.AlterMergeTableCmd:
		return e.applyAlterMergeTable(s)
	case *parser.CreateMergeTableCmd:
		// CreateMergeTableCmd has no NoTimeReceived field of its own
		// (a distinct, existing command this session didn't extend) —
		// the scope-wide default alone decides for a merge-table
		// create, matching the same rule .create table follows when
		// its own per-table property is unset.
		schema := e.withTimeReceivedColumn(s.Schema, false)
		if err := e.Catalog.CreateMergeTable(s.TableName, schema); err != nil {
			return nil, err
		}
		return nil, e.persistDiscoverySchema(s.TableName, e.Catalog.GetTable(s.TableName).Schema)
	case *parser.DropTableCmd:
		return nil, e.dropTableComplete(s.TableName)
	case *parser.ShowTablesCmd:
		return e.showTables()
	case *parser.ShowTableExtentsCmd:
		return e.showTableExtents(s.TableName)
	case *parser.ShowDatabaseCmd:
		return e.showDatabase()
	case *parser.PipedCommand:
		result, err := e.Execute(s.Inner)
		if err != nil {
			return nil, err
		}
		return e.applyPipeline(result, s.Operators)
	case *parser.HelpCmd:
		return e.showHelp()
	case *parser.CompactTableCmd:
		return e.applyCompactTable(s)
	case *parser.GCTableCmd:
		return e.applyGCTable(s)
	case *parser.CompactDatabaseCmd:
		return e.applyCompactDatabase(s)
	case *parser.GCDatabaseCmd:
		return e.applyGCDatabase(s)
	case *parser.CreateFunctionCmd:
		return e.applyCreateFunction(s)
	case *parser.ShowFunctionsCmd:
		return e.applyShowFunctions()
	case *parser.ShowFunctionCmd:
		return e.applyShowFunction(s)
	case *parser.DropFunctionCmd:
		return e.applyDropFunction(s)
	case *parser.CreateMaterializedViewCmd:
		return e.applyCreateMaterializedView(s)
	case *parser.CreateOrAlterGraphModelCmd:
		return e.applyCreateOrAlterGraphModel(s)
	case *parser.DropGraphModelCmd:
		return e.applyDropGraphModel(s)
	case *parser.ShowGraphModelsCmd:
		return e.applyShowGraphModels(s)
	case *parser.MakeGraphSnapshotCmd:
		return e.applyMakeGraphSnapshot(s)
	case *parser.ShowGraphSnapshotsCmd:
		return e.applyShowGraphSnapshots(s)
	case *parser.DropGraphSnapshotCmd:
		return e.applyDropGraphSnapshot(s)
	case *parser.GraphModelPolicyCmd:
		return e.applyGraphModelPolicy(s)
	case *parser.ShowOperationsCmd:
		return e.applyShowOperations(s)
	case *parser.ShowMaterializedViewsCmd:
		return e.applyShowMaterializedViews()
	case *parser.DropMaterializedViewCmd:
		return e.applyDropMaterializedView(s)
	case *parser.ChunkFileCmd:
		return e.applyChunkFile(s)
	case *parser.EmbedIntoCmd:
		return e.applyEmbedInto(s)
	case *parser.SetCmd:
		return e.setCreate(s)
	case *parser.SetOrAppendCmd:
		return e.setOrAppend(s)
	case *parser.DeleteRecordsCmd:
		return e.applyDeleteRecords(s)
	case *parser.UpdatePolicyCmd:
		return e.applyUpdatePolicyCmd(s)
	case *parser.EncodingPolicyCmd:
		return e.applyEncodingPolicyCmd(s)
	case *parser.ShowCalloutPolicyCmd:
		return e.applyShowCalloutPolicy()
	case *parser.ShowDatabasesCmd:
		return e.applyShowDatabases()
	case *parser.ExecuteScriptCmd:
		return e.applyExecuteScript(s)
	case *parser.IngestInlineCmd:
		if err := e.checkDirectWrite(s.TableName, "ingest"); err != nil {
			return nil, err
		}
		return e.ingestInline(s.TableName, s.Data)
	case *parser.IngestIntoCmd:
		return e.ingestInto(s)
	case *parser.IngestCSVCmd:
		if err := e.checkDirectWrite(s.TableName, "ingest"); err != nil {
			return nil, err
		}
		return e.ingestCSVFile(s.TableName, s.FilePath)
	case *parser.MergeExtentsCmd:
		// ADX's name for merging a table's extents; on disk that is
		// .compact (supersession, no metadata file to rewrite).
		if e.Catalog.IsDiscovery() {
			return e.applyCompactTable(&parser.CompactTableCmd{TableName: s.TableName})
		}
		return e.mergeExtents(s.TableName)
	case *parser.DropExtentCmd:
		// An id can name extents of several tables in a database
		// written before ids were allocated uniquely; never guess.
		tableName := s.TableName
		if tableName == "" {
			owners := e.Catalog.ExtentTables(s.ExtentID)
			if len(owners) > 1 {
				return nil, fmt.Errorf(".drop extent %s: id is used by extents of tables %s; "+
					"name the table with .drop extent %s from <Table>",
					s.ExtentID, strings.Join(owners, ", "), s.ExtentID)
			}
			if len(owners) == 0 {
				return nil, fmt.Errorf("extent %q not found", s.ExtentID)
			}
			tableName = owners[0]
		}
		if err := e.Catalog.RemoveExtentFrom(tableName, s.ExtentID); err != nil {
			return nil, err
		}
		result := types.NewTable("", types.Schema{
			Columns: []types.Column{{Name: "Result", Type: types.TypeString}},
		})
		result.AddRow(types.Row{fmt.Sprintf("Dropped extent %s from table %s", s.ExtentID, tableName)})
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported statement type: %T", stmt)
	}
}

// --- Query Execution ---

// setLetContext installs (or clears, with nil) the engine's active let
// context, which the evaluator reads through the engine it is threaded
// with. executeCompound pairs it with defer so error paths
// cannot leak bindings into subsequent statements.
func (e *Engine) setLetContext(ctx *LetContext) {
	e.letContext = ctx
}

// lets returns the active let context; nil-safe, so code holding no
// engine (eng == nil) sees no bindings.
func (e *Engine) lets() *LetContext {
	if e == nil {
		return nil
	}
	return e.letContext
}

// executeCompound evaluates let bindings in order, then executes the final statement.
func (e *Engine) executeCompound(cs *parser.CompoundStatement) (*types.Table, error) {
	if err := e.applyQueryOptions(cs.Options); err != nil {
		return nil, err
	}
	ctx := &LetContext{
		Scalars:     make(map[string]types.Value),
		ScalarTypes: make(map[string]types.KQLType),
		Functions:   make(map[string]*parser.FunctionDef),
		Tables:      make(map[string]*types.Table),
		// Parent = the enclosing scope's own context, if any — see
		// LetContext's own doc comment for the real, live scoping bug
		// this fixes. e.letContext here is still whatever was active
		// BEFORE this call installs ctx below (prevCtx, captured just
		// after this literal), so using it directly as Parent is
		// correct and doesn't need its own separate variable.
		Parent: e.letContext,
	}

	// Install the context once; it is mutated in place as bindings
	// evaluate, so earlier lets are visible to later ones.
	//
	// The deferred restore covers every exit path, including mid-loop
	// errors -- but restores the PRIOR context (whatever was active
	// before this call), not unconditionally nil. An earlier version
	// always cleared to nil, which was correct for a top-level call
	// (where the prior value already IS nil) but a real, live bug for
	// a NESTED one: executeCompound can call itself recursively (a
	// stored function's tabular argument whose own text has its own
	// let binding, e.g. MyFilter((let x = 10; T | where Y >= x), 9) --
	// see stored_functions.go's bindStoredFunctionArgs and this
	// function's own new CompoundStatement case just above). The
	// INNER call's defer firing unconditionally-to-nil wiped out the
	// OUTER function-level context (which still held v, the scalar
	// parameter) partway through evaluating the outer context's own
	// let bindings, well before the outer call's own defer had a
	// chance to run -- surfacing as "where: column v not found" for a
	// parameter that WAS correctly bound moments earlier, simply
	// erased by the inner call's own cleanup. Same "save the prior
	// value, don't just clear" principle already applied twice this
	// session (activeEngine, bindStoredFunctionArgs) for the identical
	// class of nested-call bug.
	prevCtx := e.letContext
	e.setLetContext(ctx)
	defer e.setLetContext(prevCtx)

	// bindLet evaluates one let binding into ctx.
	var bindLet func(let *parser.LetStatement) error
	bindLet = func(let *parser.LetStatement) error {
		switch v := let.Value.(type) {
		case *parser.CompoundStatement:
			// A tabular let bound to a value that ITSELF has its own
			// let bindings — e.g. a stored function's tabular
			// argument whose text is "(let x = 10; T | where Y >= x)"
			// (bindStoredFunctionArgs, stored_functions.go). Routed
			// through e.Execute (the general entry point, which
			// already correctly dispatches a CompoundStatement to
			// THIS same function, recursively) rather than
			// e.executeQuery directly, since executeQuery only
			// accepts a bare *parser.Query and has no let-handling of
			// its own at all. Found live, not hypothetical: a real
			// gap surfaced during systematic review of tabular
			// stored-function parameters — this case previously
			// didn't exist, so a CompoundStatement stored here fell
			// through with no matching case, silently doing nothing
			// (let.Value's evaluation was simply skipped).
			result, err := e.Execute(v)
			if err != nil {
				return fmt.Errorf("let %s: %w", let.Name, err)
			}
			ctx.Tables[let.Name] = result

		case *parser.Query:
			if e.queryYieldsGraph(v) {
				g, err := e.executeGraphQuery(v)
				if err != nil {
					return fmt.Errorf("let %s: %w", let.Name, err)
				}
				if ctx.Graphs == nil {
					ctx.Graphs = make(map[string]*Graph)
				}
				ctx.Graphs[let.Name] = g
				break
			}
			// Tabular let: execute the query and store result. A value
			// that turns out to be a graph (a function returning one)
			// binds as a graph.
			e.graphResultDepth++
			result, err := e.executeQuery(v)
			e.graphResultDepth--
			if g := e.takeGraphResult(result); err == nil && g != nil {
				if ctx.Graphs == nil {
					ctx.Graphs = make(map[string]*Graph)
				}
				ctx.Graphs[let.Name] = g
				break
			}
			if err != nil {
				return fmt.Errorf("let %s: %w", let.Name, err)
			}
			ctx.Tables[let.Name] = result

		case *parser.PrecomputedTable:
			// A tabular let already bound to a computed result — see
			// PrecomputedTable's own doc comment (ast.go) for why
			// this exists (bindStoredFunctionArgs' own fix for a real,
			// live bug: a tabular argument referencing a caller-scope
			// table must be captured while the caller's own
			// LetContext is still current, not re-resolved later
			// against this function's freshly-installed one).
			ctx.Tables[let.Name] = v.Table

		case *parser.ScalarExpr:
			// `let m = s;` where s names a tabular or graph let in
			// scope: an alias of that table, not a column reference.
			if ref, ok := v.Expr.(*parser.ColumnRef); ok {
				if _, isScalar := ctx.LookupScalar(ref.Name); !isScalar {
					if t, ok := ctx.LookupTable(ref.Name); ok {
						ctx.Tables[let.Name] = t
						break
					}
					if g, ok := ctx.LookupGraph(ref.Name); ok {
						if ctx.Graphs == nil {
							ctx.Graphs = make(map[string]*Graph)
						}
						ctx.Graphs[let.Name] = g
						break
					}
				}
			}
			// A bare call of a tabular function (stored or let-bound)
			// parses as a scalar call; bind it as the query it is.
			// (FuncCall names are lowercased; the raw text keeps the
			// function's own spelling.)
			if _, ok := v.Expr.(*parser.FuncCall); ok && e.isTabularFunction(strings.TrimSpace(strings.SplitN(v.Raw, "(", 2)[0])) {
				if q, err := parser.Parse(v.Raw); err == nil {
					if qq, ok := q.(*parser.Query); ok {
						return bindLet(&parser.LetStatement{Name: let.Name, Value: qq, IsView: let.IsView})
					}
				}
			}
			// Scalar let: evaluate the expression. substituteToScalars
			// runs first (see its own doc comment, eval.go, for why —
			// evalExpr itself has no case for ToScalarExpr at all, by
			// design) so `let x = toscalar(T | summarize max(Y))` — the
			// single most common real-world toscalar() pattern per
			// Microsoft's own docs — resolves correctly.
			// Use a dummy single-row table for evaluation context
			rewritten, err := substituteToScalars(e, v.Expr)
			if err != nil {
				return fmt.Errorf("let %s: %w", let.Name, err)
			}
			val, err := evalExpr(e, rewritten, &types.Schema{}, types.Row{})
			if err != nil {
				return fmt.Errorf("let %s: %w", let.Name, err)
			}
			ctx.Scalars[let.Name] = val
			// ScalarTypes captures the KQL type via the same
			// expression-based inference applyPrint/applyExtend/
			// applyProject already use for every other column — NOT
			// derived from val's own Go runtime type, which is
			// genuinely ambiguous for an int64 (long vs datetime vs
			// timespan all share that representation internally).
			// See LookupScalarType's own doc comment for the real,
			// live bug this closes.
			ctx.ScalarTypes[let.Name] = inferExprType(e, rewritten, &types.Schema{})

		case *parser.FunctionDef:
			// UDF: register for call resolution during expression evaluation
			ctx.Functions[let.Name] = v

		default:
			return fmt.Errorf("let %s: unsupported value type %T", let.Name, let.Value)
		}
		if let.IsView {
			if ctx.Views == nil {
				ctx.Views = map[string]bool{}
			}
			ctx.Views[let.Name] = true
		}
		return nil
	}

	// A batch runs its tabular statements in order, each seeing the
	// lets written before it and the names earlier statements bound
	// with `as`. The first statement's result is the primary one; the
	// rest (and any fork/facet tables) follow it in ExecuteAll.
	if len(cs.Batch) > 0 {
		var results []*types.Table
		saved := e.extraResults
		li := 0
		run := func(st parser.Statement, letsBefore int) error {
			for ; li < letsBefore && li < len(cs.Lets); li++ {
				if err := bindLet(cs.Lets[li]); err != nil {
					return err
				}
			}
			e.extraResults = nil
			t, err := e.Execute(st)
			if err != nil {
				return err
			}
			if t != nil && !isNoResult(t) {
				results = append(results, t)
			}
			results = append(results, e.extraResults...)
			return nil
		}
		for k, st := range cs.Batch {
			if err := run(st, cs.BatchLetsBefore[k]); err != nil {
				e.extraResults = saved
				return nil, err
			}
		}
		if err := run(cs.Final, len(cs.Lets)); err != nil {
			e.extraResults = saved
			return nil, err
		}
		e.extraResults = saved
		if len(results) == 0 {
			return nil, nil
		}
		e.extraResults = append(e.extraResults, results[1:]...)
		return results[0], nil
	}

	for _, let := range cs.Lets {
		if err := bindLet(let); err != nil {
			return nil, err
		}
	}

	// Execute final statement with full context
	return e.Execute(cs.Final)
}

// executeQuery is a thin wrapper over executeQueryRaw that applies the
// _TimeReceived visibility rule (see timereceived.go) uniformly to
// every result, regardless of which internal path (generic scan,
// columnar aggregate/top-N fast paths, federation, a stored function
// or materialized view's own internal query execution) actually
// produced it -- a single interception point rather than threading
// this concern through every individual return statement inside
// executeQueryRaw, several of which exist for genuinely different
// fast-path reasons.
//
// Safe for internal, recursive callers too (federation.go,
// stored_functions.go, materialized_views.go, mv_maintenance.go all
// call e.executeQuery / remoteEng.executeQuery for their own internal
// purposes): any internal computation that actually NEEDS
// _TimeReceived does so via a query that explicitly references it by
// name (e.g. a materialized view's own arg_max(_TimeReceived, *) by
// Id), which the explicit-reference exemption below already covers --
// nothing that genuinely depends on the column loses access to it.
// Lower-level, non-executeQuery paths (compact.go's own ScanExtent
// calls, mv_maintenance.go's readMaterializedTableRaw) are
// deliberately NOT wrapped here at all -- those are storage-level
// operations that must always see every real column regardless of
// this display-layer rule, never query-result-shaped output a user
// would see.
func (e *Engine) executeQuery(q *parser.Query) (*types.Table, error) {
	// Save/restore letContext around a bare (non-compound) query, but
	// ONLY when this query's own pipeline actually contains an AsOp --
	// applyAs (operators.go) is the only thing that can lazily create
	// and install a LetContext mid-pipeline for a query with no `let`
	// statements at all; restore the previous context for exactly
	// those queries.
	if queryNeedsLetContextRestore(q.Operators) {
		prevCtx := e.letContext
		defer e.setLetContext(prevCtx)
	}

	result, err := e.executeQueryRaw(q)
	if err != nil {
		return nil, err
	}
	return hideTimeReceivedUnlessExplicit(result, q.Operators), nil
}

// queryNeedsLetContextRestore reports whether any operator in the
// pipeline can lazily create/mutate e.letContext mid-pipeline (AsOp,
// InvokeOp — see executeQuery's own doc comment for why this check
// exists). Named for what it guards rather than for AsOp specifically
// since InvokeOp (2026-08-15) shares the exact same lazy-context-
// creation shape applyAs already established (see applyInvoke's own
// doc comment) and needs the identical protection.
func queryNeedsLetContextRestore(operators []parser.Operator) bool {
	for _, op := range operators {
		switch op.(type) {
		case *parser.AsOp, *parser.InvokeOp:
			return true
		}
	}
	return false
}

func (e *Engine) executeQueryRaw(q *parser.Query) (*types.Table, error) {
	// The source name labels $table for a piped search; restored for
	// nested queries (join and union legs, subqueries).
	prevSource := e.pipelineSource
	e.pipelineSource = q.Source
	defer func() { e.pipelineSource = prevSource }()

	// Step 1: Resolve source table (check let context first, then catalog).
	// LookupTable walks the parent chain, not just e.letContext's own
	// local map — see LetContext's own doc comment for why.
	if letTable, ok := e.letContext.LookupTable(q.Source); ok {
		// Source is a let-bound tabular result — apply operators directly
		result := types.NewTable(q.Source, letTable.Schema)
		result.Rows = append(result.Rows, letTable.Rows...)
		return e.applyPipeline(result, q.Operators)
	}

	if g, ok := e.letContext.LookupGraph(q.Source); ok && q.Source != "" {
		return e.applyGraphPipeline(g, q.Operators)
	}

	// Table-valued function source (csv, json, ndjson, vortex)
	if q.SourceFunc != nil {
		return e.executeTableFunc(q)
	}

	// Cross-database (filesystem-federated) source — resolveFederatedTable
	// does the whole alias resolution, remote-engine open, and scan,
	// pushing down as many of q.Operators as it safely can (see
	// federation.go's splitPushableFederationOps for exactly which
	// ones and why) and reporting back whichever ones weren't pushed.
	// Only those REMAINING operators run through the normal local
	// pipeline below — pipeline stages have no notion of which engine
	// produced their input table, so this only needs to intervene at
	// the source and hand off what's left, not thread pushdown
	// awareness through every operator itself.
	if q.SourceDB == nil && q.Source != "" && (strings.HasPrefix(q.Source, "database(") || strings.HasPrefix(q.Source, "cluster(")) {
		// A qualified name passed as a plain source (union and find
		// legs, wildcard expansions).
		if ref := parser.ParseDatabaseTableRef(q.Source); ref != nil {
			q = &parser.Query{SourceDB: ref, Operators: q.Operators}
		}
	}
	if q.SourceDB != nil {
		result, remaining, err := e.resolveFederatedTable(q.SourceDB, q.Operators)
		if err != nil {
			return nil, err
		}
		return e.applyPipeline(result, remaining)
	}

	// Stored (persisted, tabular) function call — see
	// stored_functions.go's resolveStoredFunction. Same shape as the
	// federation case immediately above: resolve at the source, then
	// hand off to the normal pipeline unchanged.
	if q.SourceFuncCall != nil && (q.SourceFuncCall.Name == "table" || q.SourceFuncCall.Name == "materialized_view") {
		// table(name): a table (or tabular let) named by a scalar,
		// e.g. a function parameter: table(edgesTableName).
		// materialized_view(name [, max_age]): views are always
		// current here, so max_age has nothing to bound.
		call := q.SourceFuncCall
		if call.Name == "materialized_view" && len(call.ArgTexts) == 2 {
			c := *call
			c.ArgTexts = c.ArgTexts[:1]
			call = &c
		}
		name, err := e.evalSourceNameArg(call.Name, call)
		if err != nil {
			return nil, err
		}
		return e.executeQueryRaw(&parser.Query{Source: name, Operators: q.Operators})
	}
	if q.SourceFuncCall != nil && q.SourceFuncCall.Name == "graph" {
		g, err := e.resolveGraphSource(q.SourceFuncCall)
		if err != nil {
			return nil, err
		}
		return e.applyGraphPipeline(g, q.Operators)
	}
	if q.SourceFuncCall != nil {
		e.graphResultDepth++
		result, err := e.resolveStoredFunction(q.SourceFuncCall)
		e.graphResultDepth--
		if err != nil {
			return nil, err
		}
		if g := e.takeGraphResult(result); g != nil {
			// A function returning a graph: f(x) | graph-match ...
			return e.applyGraphPipeline(g, q.Operators)
		}
		return e.applyPipeline(result, q.Operators)
	}

	// If q.Source is a materialized view currently mid-merge (see
	// mv_maintenance.go), wait for that merge to finish BEFORE
	// resolving the table definition below — not after, which was a
	// real, live ordering bug caught during testing: an earlier
	// version placed this wait AFTER tableDef was already fetched,
	// so even though the wait correctly blocked until the merge
	// finished, tableDef itself still pointed at the STALE, pre-merge
	// catalog.Table object (merging replaces a materialized view's
	// table via dropTableComplete + a fresh CreateTable under the same
	// name, installing a genuinely different object in the catalog's
	// map — waiting doesn't retroactively refresh a pointer captured
	// before the wait). The read would then try to scan extents that
	// dropTableComplete had already archived, failing with "no such
	// file or directory" — not a data race the Go race detector could
	// have caught (no concurrent access to the SAME memory without
	// synchronization — the bug was a stale value already safely
	// copied out before the synchronization point existed at all), so
	// only surfaced via a real, disk-backed multi-write test, not -race
	// or inspection.
	e.waitForMaterializedView(q.Source)

	tableDef := e.Catalog.GetTable(q.Source)
	if tableDef == nil && q.Source != "" {
		// A parameterless stored function may be named without
		// parentheses, as in ADX: `G | graph-match ...`.
		if fn, ever, err := e.lookupStoredFunction(q.Source); err == nil && ever && !fn.Deleted &&
			strings.TrimSpace(strings.Trim(strings.TrimSpace(fn.Parameters), "()")) == "" {
			call := *q
			call.SourceFuncCall = &parser.StoredFunctionCall{Name: q.Source}
			call.Source = ""
			return e.executeQuery(&call)
		}
		// Likewise a parameterless let-bound tabular function.
		if fn, ok := e.letContext.LookupFunction(q.Source); ok && fn.Tabular && len(fn.Params) == 0 {
			call := *q
			call.SourceFuncCall = &parser.StoredFunctionCall{Name: q.Source}
			call.Source = ""
			return e.executeQuery(&call)
		}
	}
	if tableDef == nil {
		// Check if first operator is PrintOp (no source table needed)
		if q.Source == "" && len(q.Operators) > 0 {
			if _, ok := q.Operators[0].(*parser.PrintOp); ok {
				result, err := e.applyPrint(q.Operators[0].(*parser.PrintOp))
				if err != nil {
					return nil, err
				}
				// Apply remaining pipeline operators after print
				return e.applyPipeline(result, q.Operators[1:])
			}
			// Check for DataTableOp
			if dt, ok := q.Operators[0].(*parser.DataTableOp); ok {
				result, err := e.applyDataTable(dt)
				if err != nil {
					return nil, err
				}
				return e.applyPipeline(result, q.Operators[1:])
			}
			// Check for RangeOp
			if ro, ok := q.Operators[0].(*parser.RangeOp); ok {
				result, err := e.applyRange(ro)
				if err != nil {
					return nil, err
				}
				return e.applyPipeline(result, q.Operators[1:])
			}
			if so, ok := q.Operators[0].(*parser.SearchOp); ok {
				result, err := e.applySearch(so)
				if err != nil {
					return nil, err
				}
				return e.applyPipeline(result, q.Operators[1:])
			}
			if uo, ok := q.Operators[0].(*parser.UnionOp); ok && uo.Standalone {
				result, err := e.applyUnion(nil, uo)
				if err != nil {
					return nil, err
				}
				return e.applyPipeline(result, q.Operators[1:])
			}
			if fo, ok := q.Operators[0].(*parser.FindOp); ok {
				result, err := e.applyFind(fo)
				if err != nil {
					return nil, err
				}
				return e.applyPipeline(result, q.Operators[1:])
			}
		}
		return nil, fmt.Errorf("table %q not found", q.Source)
	}

	// Metadata fast path: `T | count` as the first operator needs no
	// scan — the catalog already holds per-extent row counts (set at
	// ingest/merge). Only the leading position qualifies: any earlier
	// operator could error or change row count, which the shortcut
	// would mask.
	if len(q.Operators) > 0 {
		if _, ok := q.Operators[0].(*parser.CountOp); ok {
			var total int64
			for _, ext := range tableDef.Extents {
				total += ext.RowCount
			}
			if e.Verbose {
				fmt.Fprintf(os.Stderr, "[scan] count answered from catalog metadata (%d extents)\n", len(tableDef.Extents))
			}
			result := types.NewTable("", types.Schema{
				Columns: []types.Column{{Name: "Count", Type: types.TypeLong}},
			})
			result.AddRow(types.Row{total})
			return e.applyPipeline(result, q.Operators[1:])
		}
	}

	// Columnar aggregation fast path: scan → where → summarize with
	// exact vector predicates and typed accumulators — rows are never
	// materialized. Falls back to the row engine when any predicate,
	// aggregate, or by-expression is outside the supported set.
	if plan := planColumnarAggregate(e, q.Operators, &tableDef.Schema); plan != nil {
		result, err := e.runColumnarAggregate(tableDef, plan)
		if err != nil {
			return nil, err
		}
		return e.applyPipeline(result, q.Operators[plan.consumed:])
	}

	// Columnar top-N fast path: scan → where → sort|take (or top) with
	// per-extent bounded heaps over typed vectors. Only heap-resident
	// rows are boxed; peak memory is one chunk plus N rows per extent.
	if plan := planColumnarTopN(e, q.Operators, &tableDef.Schema); plan != nil {
		result, err := e.runColumnarTopN(tableDef, plan, q.Operators)
		if err != nil {
			return nil, err
		}
		return e.applyPipeline(result, q.Operators[plan.consumed:])
	}

	// Columnar filter fast path: leading where clauses evaluated on
	// vectors, boxing only the rows that survive.
	if preds, consumed, ok := planColumnarFilter(e, q.Operators, &tableDef.Schema); ok {
		result, err := e.runColumnarFilter(tableDef, preds, q.Operators)
		if err != nil {
			return nil, err
		}
		return e.applyPipeline(result, q.Operators[consumed:])
	}

	// Step 2-3: pushdown-projected, zone-pruned scan — factored into
	// scanTableProjected specifically so resolveFederatedTable
	// (federation.go) can reuse the exact same pushdown analysis
	// against a REMOTE table, not just this local one. See that
	// function's own doc comment for why: without this, federation
	// always pulled a remote table's full contents regardless of what
	// the local pipeline did with it afterward, a known, documented
	// limitation until this reuse closed it.
	result, err := e.scanTableProjected(tableDef, q.Source, q.Operators)
	if err != nil {
		return nil, err
	}

	// Step 4: Apply operators in pipeline order against projected schema
	return e.applyPipeline(result, q.Operators)
}

// scanExtents fills result with rows from every extent of tableDef.
//
// Three strategies, chosen from the pipeline shape:
//   - row limit (take/limit reachable through 1:1 operators): sequential
//     scan stopping as soon as enough rows are collected — later extents
//     are never opened, and chunk iteration inside an extent stops early
//   - multiple extents, no limit: extents scan concurrently (bounded by
//     NumCPU); per-extent results are merged in extent order so output
//     is deterministic and identical to the sequential scan
//   - single extent, no limit: direct scan, no goroutine overhead
//
// scanTableProjected runs the pushdown-projected, zone-pruned scan
// shared by both a local table read (executeQuery, above) and a
// federated (cross-scope) table read (federation.go's
// resolveFederatedTable) — extracted here specifically so the SAME
// pushdown analysis (RequiredColumns, extractZoneFilter) applies to
// both, rather than federation reimplementing (or worse, forgetting
// to reimplement) it separately. sourceName is used only for the
// verbose diagnostic and the result table's own Name field; tableDef
// and operators may belong to a DIFFERENT engine than e itself calls
// this on (federation.go calls remoteEng.scanTableProjected(...), not
// e.scanTableProjected(...), so scanExtents runs against the remote
// engine's own catalog/extent files, not the local one's).
func (e *Engine) scanTableProjected(tableDef *catalog.Table, sourceName string, operators []parser.Operator) (*types.Table, error) {
	projectedCols := RequiredColumns(&tableDef.Schema, operators)

	scanCols := projectedCols
	if scanCols == nil {
		scanCols = tableDef.Schema.ColumnNames()
	}

	projectedSchema := buildProjectedSchema(&tableDef.Schema, scanCols)
	zoneFilter := extractZoneFilter(e, operators, &tableDef.Schema)

	if e.Verbose {
		total := len(tableDef.Schema.Columns)
		scanned := len(scanCols)
		skipped := total - scanned
		fmt.Fprintf(os.Stderr, "[scan] table=%s extents=%d columns=%d/%d (skipping %d)\n",
			sourceName, len(tableDef.Extents), scanned, total, skipped)
		fmt.Fprintf(os.Stderr, "[scan] projected: %v\n", scanCols)
		if zoneFilter != nil {
			fmt.Fprintf(os.Stderr, "[scan] zone filter: %s\n", zoneFilter)
		}
	}

	result := types.NewTable(sourceName, projectedSchema)
	if err := e.scanExtents(result, tableDef, scanCols, zoneFilter, operators); err != nil {
		return nil, err
	}
	return result, nil
}

func (e *Engine) scanExtents(result *types.Table, tableDef *catalog.Table, scanCols []string, zoneFilter *vortex.RowFilter, operators []parser.Operator) error {
	scanLimit, hasLimit := ScanRowLimit(operators)

	if hasLimit {
		if e.Verbose {
			fmt.Fprintf(os.Stderr, "[scan] row limit %d: sequential early-exit scan\n", scanLimit)
		}
		for _, ext := range tableDef.Extents {
			remaining := scanLimit - int64(len(result.Rows))
			if remaining <= 0 {
				break
			}
			extResult, err := e.ScanExtent(tableDef.Name, ext.FilePath, &tableDef.Schema, scanCols, zoneFilter, remaining)
			if err != nil {
				return fmt.Errorf("scan extent %s: %w", ext.ID, err)
			}
			for _, row := range extResult.Rows {
				result.AddRow(row)
			}
		}
		return nil
	}

	if len(tableDef.Extents) > 1 {
		workers := runtime.NumCPU()
		if workers > len(tableDef.Extents) {
			workers = len(tableDef.Extents)
		}
		if e.Verbose {
			fmt.Fprintf(os.Stderr, "[scan] parallel scan: %d extents, %d workers\n",
				len(tableDef.Extents), workers)
		}
		results := make([]*types.Table, len(tableDef.Extents))
		errs := make([]error, len(tableDef.Extents))
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for i := range tableDef.Extents {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				ext := tableDef.Extents[i]
				results[i], errs[i] = e.ScanExtent(tableDef.Name, ext.FilePath, &tableDef.Schema, scanCols, zoneFilter, 0)
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				return fmt.Errorf("scan extent %s: %w", tableDef.Extents[i].ID, err)
			}
		}
		for _, extResult := range results {
			for _, row := range extResult.Rows {
				result.AddRow(row)
			}
		}
		return nil
	}

	for _, ext := range tableDef.Extents {
		extResult, err := e.ScanExtent(tableDef.Name, ext.FilePath, &tableDef.Schema, scanCols, zoneFilter, 0)
		if err != nil {
			return fmt.Errorf("scan extent %s: %w", ext.ID, err)
		}
		for _, row := range extResult.Rows {
			result.AddRow(row)
		}
	}
	return nil
}

func (e *Engine) applyOperator(input *types.Table, op parser.Operator) (*types.Table, error) {
	switch o := op.(type) {
	case *parser.WhereOp:
		return e.applyWhere(input, o)
	case *parser.SearchOp:
		if !o.Piped {
			return nil, fmt.Errorf("search: in a pipeline, use T | search Predicate (in (...) needs the source form)")
		}
		return e.applySearchPiped(input, o)
	case *parser.ProjectOp:
		return e.applyProject(input, o)
	case *parser.ExtendOp:
		return e.applyExtend(input, o)
	case *parser.TakeOp:
		return e.applyTake(input, o)
	case *parser.SampleOp:
		return e.applySample(input, o)
	case *parser.ReduceOp:
		return e.applyReduce(input, o)
	case *parser.CountOp:
		return e.applyCount(input)
	case *parser.ConsumeOp:
		// consume reads the input and returns no columns or rows.
		return types.NewTable(input.Name, types.Schema{}), nil
	case *parser.DistinctOp:
		return e.applyDistinct(input, o)
	case *parser.SampleDistinctOp:
		return e.applySampleDistinct(input, o)
	case *parser.OrderByOp:
		return e.applyOrderBy(input, o)
	case *parser.TopOp:
		return e.applyTop(input, o)
	case *parser.SummarizeOp:
		return e.applySummarize(input, o)
	case *parser.JoinOp:
		return e.applyJoin(input, o)
	case *parser.LookupOp:
		return e.applyLookup(input, o)
	case *parser.RenderOp:
		// Visualization hint only; no effect on tabular results
		return input, nil
	case *parser.UnionOp:
		return e.applyUnion(input, o)
	case *parser.TopNestedOp:
		return e.applyTopNested(input, o)
	case *parser.MvExpandOp:
		return e.applyMvExpand(input, o)
	case *parser.MvApplyOp:
		return e.applyMvApply(input, o)
	case *parser.ForkOp:
		return e.applyFork(input, o)
	case *parser.FacetOp:
		return e.applyFacet(input, o)
	case *parser.PartitionOp:
		return e.applyPartition(input, o)
	case *parser.ProjectAwayOp:
		return e.applyProjectAway(input, o)
	case *parser.ProjectRenameOp:
		return e.applyProjectRename(input, o)
	case *parser.ProjectReorderOp:
		return e.applyProjectReorder(input, o)
	case *parser.ProjectKeepOp:
		return e.applyProjectKeep(input, o)
	case *parser.ProjectByNamesOp:
		return e.applyProjectByNames(input, o)
	case *parser.SerializeOp:
		return e.applySerialize(input, o)
	case *parser.PrintOp:
		return e.applyPrint(o)
	case *parser.DataTableOp:
		return e.applyDataTable(o)
	case *parser.RangeOp:
		return e.applyRange(o)
	case *parser.ParseOp:
		return e.applyParse(input, o)
	case *parser.ParseWhereOp:
		return e.applyParseWhere(input, o)
	case *parser.ParseKVOp:
		return e.applyParseKV(input, o)
	case *parser.MakeSeriesOp:
		return e.applyMakeSeries(input, o)
	case *parser.GetSchemaOp:
		return e.applyGetSchema(input)
	case *parser.AsOp:
		return e.applyAs(input, o)
	case *parser.ScanOp:
		return e.applyScan(input, o)
	case *parser.InvokeOp:
		return e.applyInvoke(input, o)
	case *parser.EvaluateOp:
		return e.applyEvaluate(input, o)
	default:
		return nil, fmt.Errorf("unsupported operator: %T", op)
	}
}

// rowKey generates a string key for grouping/dedup.
func rowKey(row types.Row, indices []int, schema *types.Schema) string {
	parts := make([]string, len(indices))
	for i, idx := range indices {
		parts[i] = types.FormatValue(row[idx], schema.Columns[idx].Type)
	}
	return strings.Join(parts, "\x00")
}

// evalSourceNameArg evaluates the single string argument of a
// name-taking source function such as table("T").
func (e *Engine) evalSourceNameArg(fn string, call *parser.StoredFunctionCall) (string, error) {
	if len(call.ArgTexts) != 1 {
		return "", fmt.Errorf("%s() expects one argument, the name", fn)
	}
	expr, err := parser.ParseExpr(call.ArgTexts[0])
	if err != nil {
		return "", fmt.Errorf("%s(): %w", fn, err)
	}
	v, err := evalExpr(e, expr, &types.Schema{}, types.Row{})
	if err != nil {
		return "", fmt.Errorf("%s(): %w", fn, err)
	}
	name, ok := v.(string)
	if !ok || name == "" {
		return "", fmt.Errorf("%s(): the name must be a non-empty string", fn)
	}
	return name, nil
}

// isTabularFunction reports whether name is a let-bound or stored
// function with a tabular body.
func (e *Engine) isTabularFunction(name string) bool {
	if fn, ok := e.letContext.LookupFunction(name); ok {
		return fn.Tabular
	}
	fn, ever, err := e.lookupStoredFunction(name)
	return err == nil && ever && !fn.Deleted && parser.IsTabularFunctionBody(fn.Body, fn.Parameters)
}
