---
name: gokql-knowledge-recall
description: Answer from a library of documents held in gokql, finding passages by meaning (embeddings) or by exact terms and citing each by source and line numbers. Use when asked to add documents to a searchable library, answer a question from registered sources, cite where something is stated, or update a source to a new version.
---

<!-- gokql:setup
@file skills/knowledge-recall/setup.kql
-->

# Knowledge recall in gokql

The library is one gokql database. Each document is registered in
`Sources` under a stable `Key` and a `Version`, split into chunks with
line numbers, and embedded. Answers come from the current version of
each source and carry a citation to the lines. Background reading, not needed to use this skill:
`docs/skills/knowledge-recall.md` in the gokql repository.

## Running commands

**With the gokql MCP tool** (preferred): call `gokql_query` with
`scope` (the database name) and `csl` (one command, or an array of
commands run in order). Each command's reply has `ok`, `error`,
`tables` and, for writes, `rowsAppended`.

**With the CLI**: `gokql -db /abs/path -mode json -e '<command>'`.

Embedding uses the backend in `GOKQL_EMBED` (Ollama by default); see
`docs/guide/embeddings-and-ai.md`. `Recall` embeds the question, so it
needs the same backend as `.embed-into`, set in the environment of
every command that calls it. Use one embedding model for the whole
library.

The example paths below are relative to the gokql repository; in a
real library, give `Path` and `.chunk-file` absolute paths.

## First use

Run every statement in `setup.kql` (beside this file) once. It is safe
to run again.

## Adding a document

1. Register it, `Status = "current"`, `Version = 1`, with a `Citation`
   a reader would recognise (author, title, year):

   ```kql
   .set-or-append Sources <| datatable(Key:string, Version:long, Title:string, Path:string, Citation:string, Status:string, SessionId:string)
     ["payments-runbook", 1, "Payments service runbook", "skills/knowledge-recall/example/payments-runbook-v1.md", "Payments runbook v1", "current", "s1"]
   ```

2. Chunk it with the idprefix `<Key>@v<Version>`, exactly:

   ```kql
   .chunk-file "skills/knowledge-recall/example/payments-runbook-v1.md" into Chunks with (idprefix="payments-runbook@v1")
   ```

3. Embed what is missing. The same command is safe to rerun; it
   resumes and skips what is done:

   ```kql
   .embed-into ChunkEmbeddings <| Unembedded()
   ```

`.chunk-file` reads Markdown and text; convert other formats to text
first, keeping page markers in the text if citations need pages.

## Revising a document

Never delete or re-chunk under an existing prefix. Register the new
version (same `Key`, `Version + 1`, `Status = "current"`, its own
`Path`, and a `Citation` naming the new edition), chunk it under the
new prefix, and embed. The functions read only the latest
version; older chunks stay for history. Withdraw a document by writing
its latest row again with `Status = "withdrawn"`.

## Answering

- **By meaning**: `Recall("<question>", k)` returns the `k` closest
  current chunks with `Score`, `HeadingTrail`, `Text` and `Cite`.
  Ask in full sentences. Scores are relative: read the text, and do
  not treat a top result as relevant because it is first.
- **By exact terms**: `Lookup("<terms>")` returns current chunks with
  a word beginning with each term (`migration` finds `migrations`;
  `rollback` does not find `roll back`). Use it for names, codes, numbers and
  quoted phrases, which embeddings handle poorly, and to check that a
  passage `Recall` found really says what it seems to.
- **Filter before ranking** to search one source:
  `Recall(...)` over a subset is
  `ChunkEmbeddings | join kind=inner (CurrentChunks() | where Key == "<key>") on Id | ...`.

## Rules

1. **Answer only from retrieved text**, and cite every statement with
   the chunk's `Cite` (source and lines). If nothing retrieved states
   it, say so; do not fill the gap from memory.
2. **Quote sparingly and exactly.** A paraphrase cites the same lines
   as a quote.
3. **Prefer the current version.** Cite an older version only when
   asked what a document used to say, and say which version.
4. **Never write to `Chunks` or `ChunkEmbeddings` by hand**, never
   `.drop`, `.delete` or `.set-or-replace` them.
5. Put a `SessionId` on every `Sources` row; do not write
   `_TimeReceived`.

## Checking the library

```kql
RecallLint()
```

It lists current sources with no chunks under their prefix, current
chunks with no embedding (run `.embed-into` again), unknown statuses,
and embeddings from more than one model.
