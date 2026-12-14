package engine

// help.go — .help: lists supported dot-commands as a real, queryable
// table. Found live during the backlog pass: discovering .drop extent
// existed required reading parser source; there was no in-tool way to
// find it. This list is hand-verified against parser.go's dot-command
// prefix checks, not derived automatically, so it needs a manual
// update alongside any future dot-command addition — noted here
// rather than silently drifting.

import "github.com/LaurieRhodes/gokql/pkg/types"

type helpEntry struct{ cmd, desc string }

const chunkFileHelpCmd = `.chunk-file "path" into T [with (idprefix="key")]`

var helpEntries = []helpEntry{
	{".create table T (Col: Type, ...)", "create an empty table"},
	{".create-merge table T (Col: Type, ...)", "create if absent, or add missing columns"},
	{".set T <| query", "create-only: fails if T already exists"},
	{".set-or-append T [with (extend_schema=true)] <| query", "append query's rows as a new extent, creating T if absent — prefer datatable(...) literals over CSV; a column T lacks is an error unless extend_schema adds it"},
	{".append T [with (extend_schema=true)] <| query", "as .set-or-append, but T must already exist"},
	{".set-or-replace T [with (recreate_schema=true)] <| query", "replace T's rows with the query's (the old extents are superseded, not deleted)"},
	{".delete table T records [with (whatif=true)] <| T | where P", "remove T's rows matching P; only the extents holding them are rewritten"},
	{".execute database script [with (ContinueOnErrors=true, ThrowOnErrors=true, Atomic=true)] <| commands", "run control commands in order, one per line; Atomic: an all-append script writes nothing unless every command succeeds"},
	{".alter table T policy update @'[{...}]'", "update policy: rows appended to Source run Query (Source = the new rows) into T; IsTransactional fails the source write too; BlockDirectWrites makes the policy T's only way in"},
	{".show / .delete table T policy update", "show or remove T's update policy"},
	{".alter column T.C policy encoding type='Vector16'", "store numeric arrays newly written into dynamic column C as 16-bit (bfloat16) vectors: half the bytes to read in a similarity search; type='Null' resets; maintenance never re-encodes stored rows (see .compact with vectors=vector16)"},
	{".show column T.C policy encoding / .show table T policy encoding", "show the encoding policy of a column, or of T's columns that have one"},
	{".show cluster policy callout", "the callout policy (\"callouts\" in gokql.yaml): which URIs http_request, the ai_* plugins and externaldata may reach"},
	{".show databases", "this cluster's databases: this one and those listed in gokql.yaml"},
	{".alter-merge table T (Col: Type, ...)", "add columns to an existing table; older extents read them as null"},
	{".create [ifnotexists] function [with (docstring=\"...\", folder=\"...\")] F(params) { body }", "store a function; .create-or-alter function replaces it"},
	{".create-or-alter function F(params) { body }", "create or replace a stored function"},
	{".show functions / .show function F", "list stored functions, or one function's body and parameters"},
	{".drop function F / .drop functions (F1, F2)", "drop stored functions (the plural form ignores missing ones)"},
	{".create [ifnotexists] materialized-view V on table T { T | summarize ... by ... }", "an aggregation kept current as T is appended to; query it as V or materialized_view('V')"},
	{".show materialized-views / .drop materialized-view V", "list or drop materialized views"},
	{".ingest into table T (\"path or URL\", ...) [with (format=\"csv\", ignoreFirstRecord=true)]", "ADX's ingest: read the sources as externaldata with T's schema and append them (update policies run)"},
	{".ingest inline into table T <| row1,row2,...", "append rows given as inline CSV text (no separate file)"},
	{".ingest csv into table T from \"path\"", "append a CSV file, skipping its header (gokql shorthand for .ingest into)"},
	{".drop table T", "remove a table: its extents move to .dropped/<T>_<id>/"},
	{".drop extent <guid>", "remove one specific extent by id"},
	{".merge table T extents", "merge T's extents (the same as .compact table T)"},
	{".compact table T [with (vectors=compact|vector16)]", "merge T's extents (wide rows into several), superseding (renaming, not deleting) the old ones, every value copied as stored; vectors=compact re-encodes embedding columns from JSON to compact float32; vectors=vector16 converts stored rows of the columns whose encoding policy is Vector16 (lossy, explicit)"},
	{".compact database / .gc database", "compact, or garbage-collect, every table"},
	{".gc table T", "delete the files .compact, .set-or-replace and .delete superseded — safe to run any time"},
	{chunkFileHelpCmd, "split a markdown file into paragraph-level chunks and write into T"},
	{".embed-into T [with (model=\"name\")] <| query", "bulk-embed the query's Text column into T, resumably; one model per table"},
	{".create-or-alter graph_model M ```{json}```", "define a graph model (AddNodes/AddEdges steps); each call adds a version"},
	{".make [async] graph_snapshot S from M", "freeze graph model M into snapshot S; graph(\"M\"[, \"S\"]) queries it"},
	{".show graph_models / .show graph_model M [details] [with (id=\"*\")]", "list graph models or one model's versions"},
	{".show graph_snapshots M|* / .show graph_snapshot M.S [details]", "list graph snapshots"},
	{".drop graph_model M / .drop graph_snapshot M.S / .drop graph_snapshots M", "drop a model (with its snapshots) or snapshots"},
	{".show operations [Id]", "background operations (such as .make async graph_snapshot) and their state"},
	{".show tables", "list tables with row/extent counts"},
	{".show table T extents", "list T's individual extents"},
	{".show database", "database-level summary"},
	{".help", "this list"},
}

func (e *Engine) showHelp() (*types.Table, error) {
	schema := types.Schema{Columns: []types.Column{
		{Name: "Command", Type: types.TypeString},
		{Name: "Description", Type: types.TypeString},
	}}
	t := types.NewTable("", schema)
	for _, h := range helpEntries {
		t.AddRow(types.Row{h.cmd, h.desc})
	}
	return t, nil
}
