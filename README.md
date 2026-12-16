# gokql

[![CI](https://github.com/LaurieRhodes/gokql/actions/workflows/ci.yml/badge.svg)](https://github.com/LaurieRhodes/gokql/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/LaurieRhodes/gokql)](https://github.com/LaurieRhodes/gokql/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/LaurieRhodes/gokql.svg)](https://pkg.go.dev/github.com/LaurieRhodes/gokql)
[![Licence: MIT](https://img.shields.io/github/license/LaurieRhodes/gokql)](LICENSE)

**A local knowledge engine for AI agents, in one binary.** gokql gives
an agent a durable store it can query: append-only history, graphs
over the same tables and semantic search, kept in a directory of
columnar files on your own machine. There is no server, no cloud
account and no network dependency.

The query language is KQL (Kusto Query Language), a pipeline language
that models already write well and analysts use every day. gokql is an
independent open-source engine, written from scratch in Go. People who
already work in KQL can run their queries offline with it; see
[for KQL users](#for-kql-users).

```bash
gokql -db ./notes -e '.set-or-append Findings <| datatable(Id:string, Claim:string, Confidence:string)
  ["F-1", "The nightly export holds a lock on the orders table", "tested"]'
gokql -db ./notes -mode jsonl -e 'Findings | where Confidence == "tested"'
```

## What it is for

| Use | What gokql gives you | Start here |
|---|---|---|
| **Agent memory** | A store an LLM reads and writes in a language it already knows: append-only history, current state by query, provenance links, semantic search | the [quickstart](docs/quickstart-agent-memory.md), then [agent memory](docs/skills/agent-memory.md) and its [skill](skills/agent-memory/SKILL.md) |
| **Research knowledge graphs** | Facts linked to their sources, competing hypotheses side by side, queried as graphs (KQL, GQL or openCypher) | [research graphs](docs/use-cases/research-graphs.md) and the [research register](docs/skills/research-register.md) skill |
| **Exploratory reasoning** | Hypotheses generated from alternative definitions, tested by queries, with doubt propagating along if/then edges and a frontier of what to check next | [exploratory reasoning](docs/skills/exploratory-reasoning.md) and its [skill](skills/exploratory-reasoning/SKILL.md) |
| **Truth maintenance** | Each belief kept with the reasons it is held; when a premise is withdrawn, everything that rested on it is found and flagged | the [research register](docs/skills/research-register.md), [agent memory](docs/skills/agent-memory.md) and [exploratory reasoning](docs/skills/exploratory-reasoning.md) skills |
| **A local "cluster"** | Federation of specialised databases, each a separate folder of Vortex files, so each can be kept, shared or opened read-only on its own while one KQL query reads across them with `database()` and `cluster()` | [local cluster](docs/use-cases/local-cluster.md) |

![A slowdown, three competing explanations and the evidence for and against each, drawn as a graph from a five-line query](ui/docs/images/notes-graph.png)

*Claims, competing explanations and their evidence, queried as a graph.
The window is [gokql-ui](ui/README.md), an optional separate program
for looking at a database by hand; agents and scripts use the `gokql`
binary alone.*

It is also a general local query engine: see [for KQL users](#for-kql-users).

## A taste

```kql
.set-or-append Events <| datatable(Time:datetime, User:string, Action:string, Bytes:long)
  [datetime(2026-10-01 08:00), "ana", "login", 0,
   datetime(2026-10-01 08:05), "ana", "download", 52000000,
   datetime(2026-10-01 09:10), "raj", "login", 0,
   datetime(2026-10-01 09:12), "raj", "download", 1200,
   datetime(2026-10-01 23:40), "ana", "download", 880000000]
```

```kql
Events
| where Action == "download"
| summarize Downloads = count(), TotalMB = sum(Bytes) / 1e6, Last = max(Time) by User
| order by TotalMB desc
```

```output
User  Downloads  TotalMB  Last
────  ─────────  ───────  ────
ana   2          932      2026-10-01T23:40:00Z
raj   1          0.0012   2026-10-01T09:12:00Z
(2 rows)
```

Every KQL example in this repository's documentation, except those
marked as needing a network or your own files, is run by the test
suite, and the output shown is what gokql prints.

## Why gokql

- **A language models already know.** KQL is widely used and
  extensively documented, and it has one specification, with no
  dialects to guess between. A query a model writes from general
  knowledge almost always runs as written.
- **One binary, one directory.** A database is a directory of
  self-describing Vortex columnar files. Nothing to install or run
  alongside it, no catalog file to corrupt. Any number of processes can
  read and append to the same directory.
- **Append-only, with history.** Writes add files rather than changing
  earlier ones. Every row is stamped with the time it arrived, so the
  current value of a record is one `arg_max` away and every earlier
  value is still there. (Replacing, deleting and compacting supersede
  files; nothing is removed until `.gc`.)
- **Fast where it matters.** Filters and aggregations run on the
  compressed columns in parallel: counting, filtering and grouping ten
  million rows takes tens of milliseconds on a laptop
  ([performance](docs/performance.md)).
- **Built for tools.** `-mode csv | tsv | json | jsonl | arrow | vortex`, errors as one
  line on stderr, non-zero exit on failure. An HTTP mode serves queries
  to other programs.
- **More than queries.** Graphs (KQL `make-graph`/`graph-match`, plus
  GQL and openCypher), geospatial functions (S2, H3, geohash),
  time series, text embeddings and vector search, and HTTP and LLM
  calls behind an allow-list.

## Why not SQL?

SQL is the obvious choice, and for many jobs the right one. gokql uses
KQL for four reasons that matter when the author of the query is a
model.

- **One specification.** SQL's analytical features (JSON, time
  series, graphs, vectors) differ from engine to engine in name and
  behaviour, so a model has to guess the dialect and is often wrong.
  KQL has one published specification, and gokql follows it, so a
  query written from general knowledge runs as written.
- **Queries are built a step at a time.** A KQL query is a pipeline:
  each line takes a table and returns a table. An agent can add one
  step, run it, look at the result and add the next, and a person can
  read the finished query from top to bottom. Several SQL engines have
  added a pipe syntax for the same reason.
- **A query cannot change data.** KQL has no `UPDATE` or `DELETE`.
  Writes are separate commands that append, which is what a store with
  history needs, and a read-only session cannot be talked into
  changing anything.
- **The analytical vocabulary is in the language.** Time series,
  graph matching, text parsing, pattern mining and geospatial
  functions are core operators and functions, with no extensions to
  install or choose between.

SQL engines are better at other things: transactions, updating rows
in place, recursive queries, joins on arbitrary conditions, and being
installed everywhere already. If your work is mostly those, or you
want the fastest analytics over Parquet files, use SQLite or DuckDB.

## For KQL users

gokql follows Azure Data Explorer's semantics, so queries written for
ADX, Microsoft Sentinel, Defender or Fabric run locally and offline.
It is checked against Microsoft's documentation examples and the Kusto
emulator: 983 of the 1,042 deterministic examples in Microsoft's KQL
documentation give the same results, and most of the rest are results
ADX leaves unspecified, such as row order
([compatibility](docs/compatibility.md)).

- [KQL development](docs/other-uses/kql-development.md): write and
  test queries, functions and update policies before they reach ADX or
  Sentinel
- [Security data triage](docs/other-uses/security-triage.md): hunt
  through exported sign-in logs, cloud findings and alerts
- `gokql -serve` speaks the Kusto REST protocol, so existing Kusto
  clients can connect ([serving](docs/guide/serving.md))

Coverage, generated from the engine by the test suite
([reference](docs/reference/README.md)):

| Area | Supported |
|---|---|
| Tabular operators | 51 of 51 |
| Scalar functions | 386 of 392 |
| Aggregation functions | 57 of 59 |
| Window functions | 7 of 7 |
| Plugins (`evaluate`) | 33 of 41 |
| Management commands | tables, ingestion, functions, materialized views, update policies, graph models, scripts |

What is missing is listed with reasons in the reference: mainly plugins
that would embed Python or R or need database drivers.

## Install

gokql runs on Linux and macOS. On Windows, run the Linux build under WSL2 and keep databases on the Linux filesystem (in your WSL home, not under `/mnt/c`); there is no native Windows build, because gokql relies on Unix file locking. Download `gokql` (and the optional `gokql-mcp` server) for your platform from [Releases](https://github.com/LaurieRhodes/gokql/releases), or install with Go 1.24.9 or later:

```bash
go install github.com/LaurieRhodes/gokql/cmd/gokql@latest
go install github.com/LaurieRhodes/gokql/cmd/gokql-mcp@latest   # optional: the MCP server for AI agents
gokql -version
```

Or build from source:

```bash
git clone https://github.com/LaurieRhodes/gokql.git
cd gokql
go build -o gokql ./cmd/gokql
./gokql -version
```

Storage comes from [vortex-go](https://github.com/LaurieRhodes/vortex-go), which Go fetches at the version pinned in `go.mod`. To work on both repositories together, clone vortex-go beside gokql and run `go work init . ../vortex-go`; the `go.work` file is not committed.

Then follow [getting started](docs/getting-started.md).

## Documentation

- [Quickstart: agent memory](docs/quickstart-agent-memory.md): from nothing to an agent that remembers across sessions
- [Getting started](docs/getting-started.md): first database, writes, queries, the REPL, serving
- [Guides](docs/README.md): storage, writing data, files and external data, the local cluster, graphs, geospatial, embeddings and AI, security, HTTP serving
- [Reference](docs/reference/README.md): every operator, function, aggregation, plugin, command and CLI flag, with support status
- [Compatibility with ADX](docs/compatibility.md): how parity is checked and where gokql differs
- [Performance](docs/performance.md): loading and query times over ten million rows
- [Desktop window](ui/README.md): `gokql-ui`, an optional separate program for a person to browse a database, run queries and see charts, with no server and no network
- [For AI agents](docs/for-agents.md): the compact rules an LLM needs to use gokql well ([llms.txt](llms.txt))
- [Development](docs/dev/README.md): architecture, building, testing, contributing

## Relationship to Microsoft's KQL

gokql is an independent Go implementation. It does not fork, embed or
translate code from Microsoft's
[Kusto-Query-Language](https://github.com/microsoft/Kusto-Query-Language)
repository, whose openly published grammar and documentation make a
project like this possible. For distributed execution, the full service
surface or enterprise support, use Azure Data Explorer; gokql is a
local, single-node engine for a narrower job. "Kusto" and "KQL" are
used here only to describe the language implemented.

## Licence

[MIT](LICENSE). Descriptions quoted from Microsoft's KQL documentation
are CC BY 4.0, attributed where they appear.
