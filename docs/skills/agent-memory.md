<!-- gokql:setup
@file skills/agent-memory/setup.kql
-->

# Agent memory

An LLM agent starts every session with no memory of the last one. The
agent-memory skill gives it a gokql database to keep tasks, findings,
decisions and corrections in, written and read in KQL, a language
models already write well. The skill itself is
[skills/agent-memory](../../skills/agent-memory/SKILL.md); this page
explains how it works.

## How it works

- **Nothing is overwritten.** Changing a record appends a new version
  with the same `Id`. A correction never erases what it corrects, and
  every earlier version stays readable.
- **Current state is a query.** Stored functions define "the latest
  version of each task", "the findings still believed" and "what
  depends on this finding". Every session and every agent reads the
  same definitions, so none writes its own.
- **Provenance and dependencies are data.** Each finding carries its
  source. Edges record which task a finding answers, which finding
  rests on which, and which replaced which, so the effect of a
  correction can be traced.
- **One directory, no server.** Any number of agents can read and
  append to the same database; read-only agents open it with
  `-readonly`.

## The data model

Three tables: work to do, things learned, and the links between them.

```mermaid
erDiagram
    TASKS {
        string Id
        string Title
        string Status
        long Priority
        string Project
        string Note
        string SessionId
    }
    FINDINGS {
        string Id
        string Kind
        string Claim
        string Confidence
        string Lifecycle
        string Project
        string Source
        string SessionId
    }
    EDGES {
        string EdgeId
        string Src
        string Dst
        string Rel
        string Basis
        string Status
        string SessionId
    }
    FINDINGS ||--o{ EDGES : "Src"
    EDGES }o--o| FINDINGS : "Dst of depends-on, supersedes, chosen-over"
    EDGES }o--o| TASKS : "Dst of about"
```

Every row also carries `_TimeReceived`, stamped by gokql when it is
written. The latest version of a record is the row with the newest
stamp for its `Id`.

| Column | Values |
|---|---|
| `Tasks.Status` | `open`, `in-progress`, `blocked`, `done`, `abandoned` |
| `Tasks.Priority` | 1 (highest) to 5 |
| `Findings.Kind` | `finding`, `decision`, `constraint`, `hypothesis`, `correction`, `citation` |
| `Findings.Confidence` | how sure: `hypothesis`, `tested`, `locked` |
| `Findings.Lifecycle` | whether still believed: `active`, `corrected`, `abandoned` |
| `Edges.Rel` | `about` (finding → task), `depends-on` (Src assumes Dst), `supersedes` (Src replaces Dst), `chosen-over` (Src preferred to Dst) |
| `Edges.Status` | `asserted`, `retracted` |

Confidence and Lifecycle are independent: a finding the user locked
can later be corrected, and the record that it was once locked
remains.

## Current state is a query

[setup.kql](../../skills/agent-memory/setup.kql) creates the tables and
seven stored functions. Agents read through the functions rather than
the tables:

```mermaid
flowchart LR
    T[(Tasks)] --> LT["LatestTasks()"] --> OT["OpenTasks()"]
    F[(Findings)] --> LF["LatestFindings()"] --> CF["CurrentFindings()"]
    E[(Edges)] --> LE["LiveEdges()"] --> CF
    LE --> DO["DependsOn(id)"]
    LF --> DO
    LF --> ML["MemoryLint()"]
    LE --> ML
```

| Function | Returns |
|---|---|
| `LatestTasks()`, `LatestFindings()` | the newest version of each record |
| `LiveEdges()` | the newest version of each edge, if asserted |
| `OpenTasks()` | unfinished tasks, highest priority first |
| `CurrentFindings()` | active findings that nothing supersedes or was chosen over |
| `DependsOn(id)` | findings that rest on `id`, directly or through others, with the number of hops |
| `MemoryLint()` | problems to fix before a session ends, including findings still resting on a corrected one |

## A worked session

An agent investigating a slow API endpoint records the task, what it
found, and a fix that depends on the finding. All rows of one table go
in one command.

```kql
.set-or-append Tasks <| datatable(Id:string, Title:string, Status:string, Priority:long, Project:string, Note:string, SessionId:string)
  ["T-1", "Find why /orders became slow", "open", 1, "shop", "", "s1",
   "T-2", "Fix the /orders slowdown", "open", 2, "shop", "", "s1"]
```

```kql
.set-or-append Findings <| datatable(Id:string, Kind:string, Claim:string, Confidence:string, Lifecycle:string, Project:string, Source:string, SessionId:string)
  ["F-1", "finding", "/orders issues one query per order line", "tested", "active", "shop", "trace 2041, orders.go:88", "s1",
   "F-2", "hypothesis", "Batching the line queries will restore p95 latency", "hypothesis", "active", "shop", "", "s1"]
```

```kql
.set-or-append Edges <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["E-1", "F-1", "T-1", "about", "", "asserted", "s1",
   "E-2", "F-2", "F-1", "depends-on", "the fix assumes the per-line queries cause the delay", "asserted", "s1",
   "E-3", "F-2", "T-2", "about", "", "asserted", "s1"]
```

Closing the first task is a new version of its row, with every column
copied from the latest one and only `Status` and `Note` changed:

```kql
.set-or-append Tasks <| datatable(Id:string, Title:string, Status:string, Priority:long, Project:string, Note:string, SessionId:string)
  ["T-1", "Find why /orders became slow", "done", 1, "shop", "answered by F-1", "s1"]
```

### A later session corrects

A second session profiles again and finds that the per-line queries
were cached; the delay comes from a lock taken on the orders table. A
correction is a new finding, the old finding written again as
`corrected`, and a `supersedes` edge saying why:

```kql
.set-or-append Findings <| datatable(Id:string, Kind:string, Claim:string, Confidence:string, Lifecycle:string, Project:string, Source:string, SessionId:string)
  ["F-3", "correction", "/orders waits on a lock taken by the nightly export", "tested", "active", "shop", "profile 2047, lock wait 1.8 s", "s2",
   "F-1", "finding", "/orders issues one query per order line", "tested", "corrected", "shop", "trace 2041, orders.go:88", "s2"]
```

```kql
.set-or-append Edges <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["E-4", "F-3", "F-1", "supersedes", "profile 2047: the line queries hit the cache; lock wait dominates", "asserted", "s2",
   "E-5", "F-3", "T-1", "about", "", "asserted", "s2"]
```

What does the correction put at risk? Everything resting on the old
finding:

```kql
DependsOn("F-1")
```

```output
Id    Claim                                               Hops
────  ─────                                               ────
F-2   Batching the line queries will restore p95 latency  1
(1 rows)
```

```mermaid
flowchart RL
    F3["F-3 correction: lock wait<br/>active"] -- supersedes --> F1["F-1 per-line queries<br/>corrected"]
    F2["F-2 batching will fix it<br/>hypothesis"] -- depends-on --> F1
    F1 -. about .-> T1["T-1 find the cause<br/>done"]
    F2 -. about .-> T2["T-2 fix it<br/>open"]
```

F-2 is now built on a finding that no longer holds, and the
end-of-session check says so until the agent decides:

```kql
MemoryLint()
```

```output
Problem                                                           Id
───────                                                           ────
active, but depends on F-1, which is no longer active: review it  F-2
(1 rows)
```

The agent revises it, re-confirms it, or abandons it, and records the
decision in an edge so the reason is kept. Batching queries cannot
shorten a lock wait, so it abandons F-2 and retracts the dependency
with the reason:

```kql
.set-or-append Findings <| datatable(Id:string, Kind:string, Claim:string, Confidence:string, Lifecycle:string, Project:string, Source:string, SessionId:string)
  ["F-2", "hypothesis", "Batching the line queries will restore p95 latency", "hypothesis", "abandoned", "shop", "", "s2"]
```

```kql
.set-or-append Edges <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["E-2", "F-2", "F-1", "depends-on", "abandoned: the delay is a lock wait, which batching does not shorten", "retracted", "s2"]
```

### Starting a session

A new session, or a new agent, orients itself with two reads:

```kql
CurrentFindings()
| project Id, Kind, Claim, Confidence
| order by Id asc
```

```output
Id    Kind        Claim                                                Confidence
────  ────        ─────                                                ──────────
F-3   correction  /orders waits on a lock taken by the nightly export  tested
(1 rows)
```

```kql
OpenTasks()
| project Id, Title, Priority
```

```output
Id    Title                     Priority
────  ─────                     ────────
T-2   Fix the /orders slowdown  2
(1 rows)
```

The full history of a record stays readable:

```kql
Findings
| where Id == "F-1"
| project Claim, Lifecycle, SessionId, _TimeReceived
| order by _TimeReceived asc
| project-away _TimeReceived
```

```output
Claim                                    Lifecycle  SessionId
─────                                    ─────────  ─────────
/orders issues one query per order line  active     s1
/orders issues one query per order line  corrected  s2
(2 rows)
```

### Ending a session

`MemoryLint()` lists what to fix before stopping: findings with no
`about` edge to a task, corrected findings that nothing supersedes,
active findings still depending on one that is no longer active, and
edges whose status is neither `asserted` nor `retracted`. Every
finding is linked to a task, the correction has its edge, and the
dependent hypothesis has been dealt with, so it finds nothing:

```kql
MemoryLint()
```

```output
Problem  Id
───────  ────
(0 rows)
```

## Installing the skill

Copy [skills/agent-memory](../../skills/agent-memory) into your agent's
skills directory (for Claude Code, `~/.claude/skills/`). The skill
works through either route:

- **The gokql MCP tool**, preferred: run
  [gokql-mcp](../../cmd/gokql-mcp/README.md) with a `gokql.yaml` that
  lists the memory database. Commands pass as JSON, with no shell
  quoting, and every write reports `rowsAppended`.
- **The CLI**: `gokql -db <dir> -mode json -e '<command>'`, or a file
  of commands piped in.

Create a database by running [setup.kql](../../skills/agent-memory/setup.kql)
once: `gokql -db ./memory -discover < skills/agent-memory/setup.kql`.

## Several agents

Agents can share one database: writes are independent files, and
`.compact` coordinates with readers ([storage](../guide/storage.md)).
Give each session its own `SessionId`. A record written by more than
one session is either a deliberate later change, as F-1's correction
here, or two agents colliding:

```kql
Findings
| summarize Sessions = dcount(SessionId) by Id
| where Sessions > 1
```

```output
Id    Sessions
────  ────────
F-1   2
F-2   2
(2 rows)
```

To keep agents off the same task, each can append a claim row
(`TaskId`, `SessionId`) before starting, then read the claims back:
the earliest `_TimeReceived` wins and the others move on. Claims older
than an agreed time can be ignored, so a stopped agent does not hold a
task for ever.

## Semantic recall

With an [embedding backend](../guide/embeddings-and-ai.md), embed the
findings and search by meaning, filtering before ranking:

```kql no-run
.embed-into FindingsEmbeddings <| CurrentFindings() | project Id, Text = Claim, Project
```

```kql no-run
let q = embed_text("why is the orders page slow?");
FindingsEmbeddings
| where Project == "shop"
| extend Score = series_cosine_similarity(Embedding, q)
| top 5 by Score desc
| join kind=inner (CurrentFindings()) on Id
| project Score, Id, Claim
```

## See also

- [The skill](../../skills/agent-memory/SKILL.md) and its [setup script](../../skills/agent-memory/setup.kql)
- [For AI agents](../for-agents.md): what an LLM should know about gokql's KQL
- [Research knowledge graphs](../use-cases/research-graphs.md): the same ideas at research scale
