# gokql documentation

Start with [getting started](getting-started.md), or with the
[agent memory quickstart](quickstart-agent-memory.md) to give an AI
agent a memory in a few minutes. Every KQL example in
these pages that is not marked as needing a network or your own files
is run by the test suite (`cmd/gokql/docs_examples_test.go`), and the
output shown is what gokql prints.

## Skills for AI agents

Ready-made skills an agent loads and follows, each with a page explaining how it works. See [skills](skills/README.md).

| Skill | For |
|---|---|
| [Agent memory](skills/agent-memory.md) | Keeping tasks, findings, decisions and corrections across sessions, with sources and dependency links |
| [Research register](skills/research-register.md) | Testing claims, with standing derived from independent lines of evidence and broken premises voiding the tests that assumed them |
| [Exploratory reasoning](skills/exploratory-reasoning.md) | Answering questions that depend on definitions, by testing every combination of alternatives and tracking which results rest on doubtful assumptions |
| [Knowledge recall](skills/knowledge-recall.md) | Answering from a library of versioned documents by meaning or exact terms, citing source and lines |
| [Serving knowledge](skills/serving-knowledge.md) | Publishing a versioned knowledge base read-only for chatbots and applications, and answering from it with citations |
| [Designing a schema](skills/designing-a-schema.md) | The patterns the skills follow, for a need none of them covers, and the [gokql skill](../skills/gokql/SKILL.md) that guides an agent to choose or design one |

## Use cases

| Page | For |
|---|---|
| [Research knowledge graphs](use-cases/research-graphs.md) | Claims linked to evidence, competing hypotheses, corrections that cascade |
| [A local cluster](use-cases/local-cluster.md) | Specialised databases kept apart and queried together |

## Other uses

| Page | For |
|---|---|
| [Security data triage](other-uses/security-triage.md) | Hunting and summarising exported sign-in logs, cloud findings and alerts |
| [KQL development](other-uses/kql-development.md) | Writing and testing queries, functions and update policies before they reach ADX |
| [Small models on a fixed schema](other-uses/small-models.md) | Why a fixed schema lets a small, briefly fine-tuned model run gokql procedures reliably on a CPU |

## Guides

| Guide | Covers |
|---|---|
| [Storage](guide/storage.md) | What is on disk, history, concurrency, compaction, dropping |
| [Writing data](guide/writing-data.md) | Every write command, current state, update policies, materialized views, stored functions |
| [Files and external data](guide/files-and-external-data.md) | CSV, JSON and Parquet as tables, `externaldata`, `infer_storage_schema`, `http_request` |
| [The local cluster](guide/cluster.md) | `gokql.yaml`, `database()`, `cluster()`, aliases, `macro-expand` |
| [Graphs](guide/graphs.md) | `make-graph`, `graph-match`, graph models and snapshots, GQL and openCypher |
| [Geospatial](guide/geospatial.md) | Distances, containment, shapes, geohash/S2/H3 cells, lookups |
| [Embeddings and AI](guide/embeddings-and-ai.md) | Embedding backends, chunking, vector search, `ai_embeddings`, `ai_chat_completion` |
| [Security](guide/security.md) | Read-only access, the callout policy, keys, serving safely |
| [Serving](guide/serving.md) | The HTTP endpoint, read-only serving, several databases |

## Reference

- [Command line](reference/cli.md): every `gokql` flag and output mode
- [Configuration](reference/configuration.md): every `gokql.yaml` setting
- [Desktop window](../ui/README.md): `gokql-ui`, a separate program for browsing a database and running queries by hand
- [MCP server](../cmd/gokql-mcp/README.md): `gokql-mcp`, its flags, scope list and the `gokql_query` tool
- [Reference index](reference/README.md): operators, functions, aggregations, plugins and commands, generated from the engine
- [Compatibility with ADX](compatibility.md)
- [Performance](performance.md)
- [For AI agents](for-agents.md) and [llms.txt](../llms.txt)

## Development

- [Development](dev/README.md): architecture, building, testing, contributing
