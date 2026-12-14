<!-- gokql:setup
@file skills/knowledge-recall/setup.kql
-->

# Knowledge recall

An agent answering from documents needs three things: to find the
passage that answers the question, to cite exactly where it is, and to
know which version of the document it is reading. The knowledge-recall
skill gives it a gokql database that holds all three. Documents are
registered as versioned sources, split into chunks that keep their
headings and line numbers, and embedded; questions are answered by
meaning or by exact terms, and every passage comes back with a
citation. The skill itself is
[skills/knowledge-recall](../../skills/knowledge-recall/SKILL.md); this
page explains how it works.

## How it works

- **Sources are registered and versioned.** Each document has a stable
  key, a version number, a path and a citation a reader would
  recognise.
- **Chunks keep their place.** `.chunk-file` splits a document into
  paragraphs, each with its heading trail and line numbers. The chunk
  Ids carry the source's key and version (`payments-runbook@v2:c005`).
- **Revisions sit beside the old text.** A new version is chunked under
  a new prefix; nothing is deleted or re-chunked in place. The
  functions read only the current version of each source, and the old
  chunks remain for "what did it say before?".
- **Two ways to search.** `Recall` ranks by meaning with embeddings;
  `Lookup` matches terms, for names, codes and numbers that
  embeddings handle poorly.
- **Every result carries its citation**, built from the source's
  citation, its path and the chunk's lines.

## The data model

```mermaid
erDiagram
    SOURCES {
        string Key
        long Version
        string Title
        string Path
        string Citation
        string Status
        string SessionId
    }
    CHUNKS {
        string Id
        string Text
        string HeadingTrail
        long StartLine
        long EndLine
        string Provenance
    }
    CHUNKEMBEDDINGS {
        string Id
        dynamic Embedding
        string Model
        string Provenance
    }
    SOURCES ||--o{ CHUNKS : "Id prefix Key@vVersion"
    CHUNKS ||--o| CHUNKEMBEDDINGS : "Id"
```

`Sources` is written by the agent. `Chunks` is written only by
`.chunk-file` and `ChunkEmbeddings` only by `.embed-into`, which
records the model behind every vector and refuses to mix models in one
table.

| Column | Values |
|---|---|
| `Sources.Status` | `current`, `withdrawn` |
| `Sources.Version` | 1, 2, …; the latest row per `Key` is the one read |

## Functions

```mermaid
flowchart LR
    S[(Sources)] --> CS["CurrentSources()"]
    CH[(Chunks)] --> CC["CurrentChunks()"]
    CS --> CC
    CC --> U["Unembedded()"] -- ".embed-into" --> CE[(ChunkEmbeddings)]
    CE --> R["Recall(question, k)"]
    CC --> R
    CC --> L["Lookup(terms)"]
    CC --> RL["RecallLint()"]
    CE --> RL
```

| Function | Returns |
|---|---|
| `CurrentSources()` | the latest row of each source, if current |
| `CurrentChunks()` | chunks of current versions, with `Key`, `Title`, `HeadingTrail` and `Cite` |
| `Unembedded()` | current chunks with no embedding yet: the input to `.embed-into` |
| `Recall(question, k)` | the `k` current chunks closest in meaning, with `Score` and `Cite` |
| `Lookup(terms)` | current chunks with a word beginning with each term |
| `RecallLint()` | sources with no chunks, chunks with no embedding, unknown statuses, mixed models |

## A worked session

An on-call agent answers questions from the payments team's runbook
and a short FAQ about card networks. The example files are in
[skills/knowledge-recall/example](../../skills/knowledge-recall/example).

### Building the library

Register both documents, chunk each under `<Key>@v<Version>`, and embed
everything not yet embedded:

```kql
.set-or-append Sources <| datatable(Key:string, Version:long, Title:string, Path:string, Citation:string, Status:string, SessionId:string)
  ["payments-runbook", 1, "Payments service runbook", "skills/knowledge-recall/example/payments-runbook-v1.md", "Payments runbook v1", "current", "s1",
   "card-faq", 1, "Card network questions", "skills/knowledge-recall/example/card-network-faq.md", "Card network FAQ", "current", "s1"]
```

```kql
.chunk-file "skills/knowledge-recall/example/payments-runbook-v1.md" into Chunks with (idprefix="payments-runbook@v1")
```

```kql
.chunk-file "skills/knowledge-recall/example/card-network-faq.md" into Chunks with (idprefix="card-faq@v1")
```

```kql
.embed-into ChunkEmbeddings <| Unembedded()
```

Each chunk keeps its place in the document:

```kql
CurrentChunks()
| project Id, HeadingTrail, StartLine, EndLine
```

```output
Id                        HeadingTrail                                                     StartLine  EndLine
────                      ────────────                                                     ─────────  ───────
payments-runbook@v1:c001  Payments service runbook > Alerts > Card authorisations failing  7          9
payments-runbook@v1:c002  Payments service runbook > Alerts > Card authorisations failing  11         13
payments-runbook@v1:c003  Payments service runbook > Alerts > Settlement file late         17         19
payments-runbook@v1:c004  Payments service runbook > Deployments                           23         24
payments-runbook@v1:c005  Payments service runbook > Rollback                              28         30
card-faq@v1:c001          Card network questions > What do gateway codes mean?             5          7
card-faq@v1:c002          Card network questions > Who do we call about a network outage?  11         12
(7 rows)
```

### Asking by meaning

The search results below were produced with `nomic-embed-text` through
Ollama. Scores depend on the model, so yours will differ.

```kql no-run
Recall("can I undo a release that changed the database?", 2)
| project Score, Id, Cite
```

```text
Score  Id                        Cite
─────  ────                      ────
0.714  payments-runbook@v1:c005  Payments runbook v1, skills/knowledge-recall/example/payments-runbook-v1.md lines 28-30
0.491  payments-runbook@v1:c003  Payments runbook v1, skills/knowledge-recall/example/payments-runbook-v1.md lines 17-19
(2 rows)
```

The rollback paragraph answers it: in this version of the runbook,
migrations are backward compatible and a rollback never needs one
reversed. A second question shows why the text must be read, not just
the score:

```kql no-run
Recall("is there a deployment freeze over the holidays?", 2)
| project Score, Id, Cite
```

```text
Score  Id                        Cite
─────  ────                      ────
0.647  payments-runbook@v1:c004  Payments runbook v1, skills/knowledge-recall/example/payments-runbook-v1.md lines 23-24
0.507  payments-runbook@v1:c001  Payments runbook v1, skills/knowledge-recall/example/payments-runbook-v1.md lines 7-9
(2 rows)
```

The closest passage is about deployments, but it says nothing about a
freeze. The right answer is that the runbook does not mention one.

### Asking by exact terms

A gateway code is a token, not a meaning. `Lookup` finds every current
chunk with a word beginning with each term:

```kql
Lookup("code 91")
| project Id, Cite
```

```output
Id                        Cite
────                      ────
card-faq@v1:c001          Card network FAQ, skills/knowledge-recall/example/card-network-faq.md lines 5-7
payments-runbook@v1:c002  Payments runbook v1, skills/knowledge-recall/example/payments-runbook-v1.md lines 11-13
(2 rows)
```

The reverse also holds. The runbook never uses the word "undo", so
an exact search for the question's own word finds nothing, where
`Recall` found the rollback passage by meaning:

```kql
Lookup("undo")
| count
```

```output
Count
─────
0
(1 rows)
```

### The runbook is revised

Version 2 raises the alert threshold, adds a holiday freeze, and warns
that rollbacks past release 4.2 need a migration reversed. The agent
registers it and chunks it under the new prefix; version 1 stays in
`Chunks`:

```kql
.set-or-append Sources <| datatable(Key:string, Version:long, Title:string, Path:string, Citation:string, Status:string, SessionId:string)
  ["payments-runbook", 2, "Payments service runbook", "skills/knowledge-recall/example/payments-runbook-v2.md", "Payments runbook v2", "current", "s2"]
```

```kql
.chunk-file "skills/knowledge-recall/example/payments-runbook-v2.md" into Chunks with (idprefix="payments-runbook@v2")
```

Before the new chunks are embedded, the check says so:

```kql
RecallLint()
```

```output
Problem                             Id
───────                             ────
5 current chunks have no embedding  ChunkEmbeddings
(1 rows)
```

```kql
.embed-into ChunkEmbeddings <| Unembedded()
```

```kql
RecallLint()
```

```output
Problem  Id
───────  ────
(0 rows)
```

The same questions now find version 2, and the answers change:

```kql no-run
Recall("can I undo a release that changed the database?", 2)
| project Score, Id, Cite
```

```text
Score  Id                        Cite
─────  ────                      ────
0.687  payments-runbook@v2:c005  Payments runbook v2, skills/knowledge-recall/example/payments-runbook-v2.md lines 29-31
0.502  payments-runbook@v2:c004  Payments runbook v2, skills/knowledge-recall/example/payments-runbook-v2.md lines 23-25
(2 rows)
```

```kql no-run
Recall("is there a deployment freeze over the holidays?", 2)
| project Score, Id, Cite
```

```text
Score  Id                        Cite
─────  ────                      ────
0.801  payments-runbook@v2:c004  Payments runbook v2, skills/knowledge-recall/example/payments-runbook-v2.md lines 23-25
0.511  payments-runbook@v2:c001  Payments runbook v2, skills/knowledge-recall/example/payments-runbook-v2.md lines 7-9
(2 rows)
```

What the runbook used to say is still there, which matters when an
incident is reviewed against the instructions in force at the time:

```kql
Chunks
| where Id startswith "payments-runbook@" and HeadingTrail endswith "Rollback"
| project Id, Text
```

```output
Id                        Text
────                      ────
payments-runbook@v1:c005  Roll back with the previous release tag. Database migrations in the
payments service are written to be backward compatible, so a rollback
never needs a migration to be reversed.
payments-runbook@v2:c005  Roll back with the previous release tag. Since release 4.2, the ledger
migration is not backward compatible: rolling back past 4.2 needs the
ledger migration reversed first, by the database on-call.
(2 rows)
```

## Answering well

- **Cite every statement** with the chunk's `Cite`, and answer only
  from retrieved text. A question the library does not answer gets
  that answer.
- **Use both searches.** `Recall` for questions in words, `Lookup` for
  names, codes, numbers and phrases, and `Lookup` again to confirm what
  a recalled passage says.
- **Read before trusting a score.** Similarity is relative to the model
  and corpus; a top result can be on the topic without answering.
- **Measure retrieval** when the library or model changes:
  `gokql -embed-eval cases.json` reports recall@K and MRR against
  hand-written questions (see [embeddings](../guide/embeddings-and-ai.md)).

## Limits

- `.chunk-file` reads Markdown and text. Convert PDFs and other formats
  first; keep page markers in the text when citations need pages.
- A new version is embedded in full, including paragraphs that did not
  change.
- `Lookup` matches word beginnings (`hasprefix`): `migration` finds
  `migrations`, but `rollback` does not find `roll back`.

## Installing the skill

Copy [skills/knowledge-recall](../../skills/knowledge-recall) into your
agent's skills directory (for Claude Code, `~/.claude/skills/`), set up
an [embedding backend](../guide/embeddings-and-ai.md), and create the
database:

```bash
gokql -db ~/library -discover < skills/knowledge-recall/setup.kql
```

A library can be queried read-only from other databases with
`database("library")`, so an [agent memory](agent-memory.md) or a
[research register](research-register.md) can cite into it.

## See also

- [The skill](../../skills/knowledge-recall/SKILL.md) and its [setup script](../../skills/knowledge-recall/setup.kql)
- [Embeddings, semantic search and AI calls](../guide/embeddings-and-ai.md): backends, `.chunk-file`, `.embed-into`, `-embed-eval`
- [Agent memory](agent-memory.md): semantic recall over findings
