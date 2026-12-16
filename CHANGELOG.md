# Changelog

What changed in each release that a user would notice. Dates are
those of the release tag.

## Unreleased

### Added

- `gokql-ui` (in `ui/`), an optional desktop window for browsing a
  database, running queries and seeing charts, graphs and reports. It
  is a separate program that runs the `gokql` binary; nothing listens
  on a port.
- Skills for AI agents, each with a setup script and a page explaining
  how it works: agent memory, research register, exploratory
  reasoning, knowledge recall and serving knowledge.
- `Vector16` column encoding policy, storing embedding vectors in 16
  bits.
- `series_cosine_similarity` accepts ADX's optional magnitude
  arguments.
- An agent memory quickstart, `CONTRIBUTING.md`, `SECURITY.md` and
  this changelog.

### Changed

- Queries served over HTTP read no local files and fetch nothing
  unless the server's configuration allows it.
- `make_set`, `make_list` and their `_if` forms give `[]` for an empty
  group, as ADX does, where they gave null.
- Faster scans: leading `where` clauses are evaluated on column
  vectors, one extent's chunks are scanned on several cores, and a
  large per-extent dictionary is decoded once per scan.

### Removed

- `docs/dev/history`, the sprint logs and backlogs from early
  development.

## 0.3.0 - 2026-12-13

The first tagged release.

- KQL over a directory of Vortex columnar files, following Azure Data
  Explorer's semantics ([compatibility](docs/compatibility.md)).
- The local cluster: `database()`, `cluster()`, `gokql.yaml`.
- Graphs in KQL, GQL and openCypher; geospatial functions (S2, H3,
  geohash); time series; embeddings and vector search.
- Update policies, materialized views, stored functions and scripts.
- File sources (`csv()`, `json()`, `ndjson()`, `parquet()`, `arrow()`,
  `vortex()`), `externaldata`, and `-mode arrow` and `-mode vortex`
  output.
- `http_request` and the `ai_*` plugins behind a callout policy.
- `gokql -serve`, speaking the Kusto REST protocol.
- `gokql-mcp`, an MCP server for AI agents.
