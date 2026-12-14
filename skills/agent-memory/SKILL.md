---
name: gokql-agent-memory
description: Keep tasks, findings, decisions and corrections across sessions in a gokql database, with sources and dependency links. Use when asked to remember project state, track open work, record a finding, decision or correction, check what a correction affects, or recall what is known from an existing memory database.
---

<!-- gokql:setup
@file skills/agent-memory/setup.kql
-->

# Agent memory in gokql

The memory is one gokql database. History is never overwritten: a
change is a new row with the same `Id`, and stored functions compute
the current state. How it works, with diagrams: `docs/skills/agent-memory.md`
in the gokql repository.

## Running commands

**With the gokql MCP tool** (preferred): call `gokql_query` with
`scope` (the database name) and `csl` (one command, or an array of
commands run in order). Pass KQL as it is, with no shell quoting. Each
command's reply has `ok`, `error`, `tables` (rows keyed by column), and
`rowsAppended` for writes. In a batch, check every entry's `ok`.

**With the CLI**: `gokql -db /abs/path -mode json -e '<command>'`.
Several commands: put them in a file separated by blank lines and run
`gokql -db /abs/path < file.kql`. Add `-readonly` when only reading.

An error names the problem: fix the command rather than resend it.

## First use

Run every statement in `setup.kql` (beside this file) once. It is safe
to run again.

## Rules

1. **Never update in place, never delete.** A change is a new row with
   the same `Id`. Do not use `.drop`, `.delete` or `.set-or-replace`.
2. **Read current state through the functions** (`LatestTasks()`,
   `LatestFindings()`, `LiveEdges()`, `OpenTasks()`,
   `CurrentFindings()`), never the base tables, except to see history.
3. **To change a record, read its latest row first**, then write a new
   row that copies every column and changes only what changed. Never
   rebuild the other columns from memory: a guessed `Title` or `Claim`
   overwrites the record.
4. **Write in batches, all rows in one bracket**, values row after row:
   `datatable(...)[row1 values..., row2 values...]`. `[...],[...]` is
   rejected. Two rows with the same `Id` must not share a command.
5. **Check `rowsAppended`** equals the number of rows sent.
6. **New edges have `Status = "asserted"`**. Any other value hides the
   edge from every function. Retract by writing the same `EdgeId` with
   `Status = "retracted"`.
7. **Every finding has a `Source`** (file and page, URL, or task Id)
   unless its `Kind` is `hypothesis`.
8. **`SessionId`**: pick one at the start, short and unique (`s` plus
   date and a letter, `s1214a`), on every row. **Ids**:
   `<T|F|E>-<SessionId>-<n>` (`F-s1214a-3`) are unique without querying.
9. Do not write `_TimeReceived`; gokql stamps it.

## Vocabulary

| Column | Values |
|---|---|
| `Tasks.Status` | `open`, `in-progress`, `blocked`, `done`, `abandoned` |
| `Tasks.Priority` | 1 (highest) to 5 |
| `Findings.Kind` | `finding`, `decision`, `constraint`, `hypothesis`, `correction`, `citation` |
| `Findings.Confidence` | `hypothesis`, `tested`, `locked` |
| `Findings.Lifecycle` | `active`, `corrected`, `abandoned` |
| `Edges.Rel` | `about` (finding → task), `depends-on` (Src assumes Dst), `supersedes` (Src replaces Dst), `chosen-over` (Src preferred to Dst) |
| `Edges.Status` | `asserted`, `retracted` |

Confidence and Lifecycle are independent: a `locked` finding can later
become `corrected`. Lock only what the user confirmed or decided.

## Start of a session

```kql
CurrentFindings() | where Confidence == "locked" | project Id, Claim, Source
```

```kql
OpenTasks() | project Id, Title, Status, Priority
```

Do not contradict a locked finding without an explicit correction.
`CurrentFindings()` unfiltered is everything currently believed.

## Recording work

A task, a finding about it, and a hypothesis that depends on the
finding:

```kql
.set-or-append Tasks <| datatable(Id:string, Title:string, Status:string, Priority:long, Project:string, Note:string, SessionId:string)
  ["T-s1214a-1", "Find why /orders became slow", "open", 1, "demo", "", "s1214a"]
```

```kql
.set-or-append Findings <| datatable(Id:string, Kind:string, Claim:string, Confidence:string, Lifecycle:string, Project:string, Source:string, SessionId:string)
  ["F-s1214a-1", "finding", "/orders issues one query per order line", "tested", "active", "demo", "trace 2041, orders.go:88", "s1214a",
   "F-s1214a-2", "hypothesis", "Batching the line queries will restore p95 latency", "hypothesis", "active", "demo", "", "s1214a"]
```

```kql
.set-or-append Edges <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["E-s1214a-1", "F-s1214a-1", "T-s1214a-1", "about", "", "asserted", "s1214a",
   "E-s1214a-2", "F-s1214a-2", "F-s1214a-1", "depends-on", "the fix assumes the per-line queries cause the delay", "asserted", "s1214a"]
```

Closing the task: read `LatestTasks() | where Id == "T-s1214a-1"`,
then write the same row with `Status = "done"` and a `Note`.

## Correcting a finding

A correction is three writes, then a review:

1. A new finding with the corrected claim and its source.
2. The old finding again, every column copied, `Lifecycle = "corrected"`.
3. A `supersedes` edge from new to old, with a `Basis` saying why.
4. `DependsOn("<old Id>")` lists everything resting on the old finding,
   directly or through others. Review each: revise it, re-confirm it,
   or tell the user.

`Kind = "correction"` alone changes nothing. Abandon a finding without
replacing it by writing it again with `Lifecycle = "abandoned"`.

## End of a session

```kql
MemoryLint()
```

It lists findings with no `about` edge to a task, corrected findings
nothing supersedes, and edges whose status is neither `asserted` nor
`retracted`. Fix each, then make sure every task you worked on has a
current status.
