# gokql-ui

A desktop window for [gokql](../README.md) databases: browse tables and columns, write KQL, read results in a
grid and see `render` charts.

![The query view: database tree, editor and results](docs/images/query.png)

gokql itself is a command-line engine built for agents and scripts.
This is the separate, optional program for a person who wants to look
at a database.

## No network, no web view

- The window is drawn by the program itself (egui). There is no
  browser engine and no system web view.
- Queries run by starting the `gokql` binary and exchanging JSON over
  its stdin and stdout. Nothing listens on any port.
- Every query is its own gokql process, as with the CLI, so agents and
  CLI sessions can use the same database directories while the window
  is open.

## Run

gokql releases newer than v0.3.0 carry a Linux amd64 build,
`gokql-ui-linux-amd64`. On other platforms, or to build it yourself,
it needs Rust 1.93 or newer:

```bash
cd ui
cargo build --release
./target/release/gokql-ui [database directory or gokql.yaml ...]
```

gokql is found from `--gokql <path>`, else the path saved in Settings,
else `GOKQL_BIN`, else `gokql` on PATH.

Open databases, query tabs, recent queries and the theme are kept in
`~/.config/gokql-ui/state.json`.

## Opening databases

The **+** button opens a file browser drawn in the window itself.
Choose either:

- a **database directory**, shown on its own in the tree; or
- a **gokql.yaml** file, gokql's own configuration format. Its
  `cluster:` name becomes a heading in the tree with the databases it
  lists underneath; `readonly: true` entries are opened read-only, and
  each entry under `clusters:` appears as a cluster of its own. A
  gokql.yaml inside a database directory brings that database in as
  the cluster's first.

```yaml
cluster: research
databases:
  - name: catalogue
    path: /data/scopes/catalogue
    readonly: true
  - name: corpus
    path: /data/scopes/corpus
```

## Using it

**Running**

- **Ctrl+Enter**, **Shift+Enter** or **F5** runs the selection, or the
  statement at the cursor. A statement is the unbroken block of lines
  around the cursor; a blank line separates statements. The block that
  will run is tinted, so you can see it before you run it.
- **Cancel** stops a running query.
- A query brings back at most 10,000 rows unless you change the row
  limit in Settings; the result says when rows were left out.
- A command that removes or replaces something (`.drop`, `.delete`,
  `.clear`, `.set-or-replace`, `.rename`, `.gc`) asks before it runs.

**The editor**

- As you type, a list offers tables, the columns of the tables the
  statement names, functions and, after a `|`, operators. **Tab** or
  **Enter** accepts, **Esc** dismisses.
- **Ctrl+/** comments or uncomments the selected lines.
- **Ctrl+F** finds text in the query: every match is marked, and
  **Enter** and **Shift+Enter** move between them. The same bar
  replaces one match or all of them.
- **Ctrl+K** inserts a snippet; see [Snippets](#snippets).
- The clock button opens the **History** panel at the right: the
  queries you have run, newest first, with a search box. Click one to
  put it in the editor; right-click to open it in a new tab, run it
  again, copy it or remove it.
- Right-click for run, cut, copy, paste, select all, comment, snippets
  and "save as a report".
- Double-click a tab to rename it. Right-click a tab to duplicate it,
  save it as a `.kql` file (in the export folder), open a `.kql` file in a
  new tab, or close the others.

**The tree**

- Click a database to make it the one the current tab queries. Each
  database has a **Functions** and a **Tables** folder; right-click a
  folder to create a function or a table, or to import a file.
- **Recent** lists the databases and gokql.yaml files you opened
  lately; click one to open it again. **Ctrl+B**
  hides or shows the panel.
- **Double-click** a table to start a query on it, a column to query
  that column of its table (inside a statement that already reads the
  table, it adds just the column), or a function to insert a call.
- **Right-click** for more:
  - database: new query tab, show tables or functions, export a schema
    script, import a file, compact, remove superseded files,
    open read-only, show in the file manager,
    refresh, copy path, close;
  - table: top 100, count, get schema, insert or copy name, create
    script, drop;
  - column: insert name, query this column, distinct values, copy name;
  - function: run, insert call, show definition, copy name, drop.
- **Import a file** takes a csv, json, ndjson, parquet or arrow file
  and opens a tab with two statements: one to look at the file and one
  to load it into a table. Nothing is loaded until you run the second.

**Results**

- Columns are as wide as the header or the first screens of rows need;
  drag a column edge to widen one. Click a column header to sort. Click a cell to select it; **Ctrl+C**
  copies it. Double-click a cell to see the whole value.
- Right-click a cell to copy the cell, the row (tab-separated, or as
  JSON) or all rows with headers, and to **filter to this value** or
  exclude it, which adds a `where` line to the query and runs it.
- The export button on the results bar, left of "Filter rows", saves the shown rows as CSV, TSV, JSON, JSON lines
  or a Markdown table, in your Downloads folder or the folder set in
  Settings. It can also copy them to the clipboard.
- A query ending in `render` gets a Chart tab: `timechart`,
  `linechart`, `areachart`, `scatterchart`, `columnchart`, `barchart`
  and `piechart`, with `title` and `kind=stacked`.

![A time chart from a query ending in render](docs/images/chart.png)

Click the **kql** badge at the top left for the version, the gokql
program in use and the link to this repository.

**Settings**: where gokql is, light, dark or follow-the-system theme,
interface size, editor text size, row limit, export folder, and clearing
the recent queries.

## Starting out

With no database open, the window offers **Open a database…** and
**Create a sample database** (a small made-up database in
`~/gokql-sample` to try queries, charts, graphs and reports on).

Until you have run your first query, the results area lists a few
queries built from the open database's own tables and columns; one
click runs one. A strip above the editor gives the three things to know
first, until you dismiss it. **F1** lists the keys.

## Snippets

![Your own snippets, in groups](docs/images/snippets.png)

A snippet is a piece of KQL kept under a name. The **Snippets** view
holds only what you put there:
**New snippet**, or right-click a statement in the editor and choose
"Save as a snippet". Give a snippet a **group** to list it under a
heading of your own; type a new group name or choose one in use.
**Ctrl+K** (or the `{}` button above the editor) inserts a snippet
without leaving the query.

A snippet may have blanks, written `{{name}}` or `{{name=default}}`.
When it is inserted, a short form asks for each blank and shows the
query it will produce. `{{table}}` offers the tables of the current
database; `{{column}}`, `{{key}}`, `{{time}}` and `{{number}}` offer
the columns of the chosen table (`time` only datetime columns,
`number` only numeric ones). A snippet without blanks is inserted as
written.

Snippets are kept on this machine in `~/.config/gokql-ui/state.json`.

## Graphs

![A graph drawn from a table of edges](docs/images/graph.png)

A query that uses the graph operators and returns rows of edges gets a
**Graph** tab:

```kql
Edges
| make-graph Src --> Dst
| graph-to-table edges
```

Choose which columns are the source, the target and the edge label
(columns named source/target, src/dst or from/to are picked for you,
else the first two). Drag the background to pan, scroll to zoom, drag a
node to move it, and hover a node to light up its edges. Colour shows
whether a node only has outgoing edges, only incoming, or both. The
view draws the first 3,000 rows.

## Reports

![Reports with counts and a chart](docs/images/reports.png)

A report is a saved query you run again to see what changed. Reports
live in the database itself: each is a stored function with no
parameters in a folder named `Reports` or `Reports/<category>`, with
its description as the docstring. So the gokql CLI and agents can run
the same reports by calling the functions.

```kql
.create-or-alter function with (folder = "Reports/Usage", docstring = "Downloads larger than 90 kB")
LargeDownloads() { Events | where Action == "download" and Bytes > 90000 }
```

In the Reports view, **Run all** runs every report of the current
database. Each card shows the row count, the change since the previous
run and when it last ran, and opens to the result table with the same
export choices. A report whose query ends in `render` opens as its chart, with
the table one click away. **New report** creates one from a form, and the report button
above the query editor saves the statement you are working on. Edit
and Delete open the command in a query tab; nothing changes until you
run it. Counts and run times are remembered on this machine, not in
the database.

## Not yet

- Right-to-left text: Arabic and Hebrew data is shown, but letters are
  not joined or ordered as they should be
- A translated interface (it is in English, as KQL itself is)

## Development

Built against egui 0.35, the newest release Rust 1.93 can compile.

```bash
cargo test
```
