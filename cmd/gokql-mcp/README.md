# gokql-mcp

An MCP server with one tool, `gokql_query`, that runs KQL against named gokql databases and returns gokql's JSON reply. It replaces running gokql through a shell: there is no quoting, nothing is shared between calls or clients, and every write reports how many rows it stored.

## Databases

The databases come from a file in the usual `gokql.yaml` format, read with gokql's own loader (`pkg/config.LoadFile`), so the same rules apply: absolute paths, no duplicate names, unknown fields are errors.

```yaml
databases:
  - name: memory
    path: /home/alex/gokql/memory
  - name: library
    path: /home/alex/gokql/library
    readonly: true
```

A database is reachable only if it is listed. `readonly: true` on an entry, or at the top level, makes every call to it read-only whatever the caller asks. The tool never creates a database: a mistyped name fails with the list of valid names. Each database's own `gokql.yaml` still loads when it is opened, so `database('alias')` queries work as usual.

## Tool

| Argument | Type | Meaning |
| --- | --- | --- |
| `scope` | string | Database name from the config |
| `csl` | string or array of strings | One command, or several run in order in one gokql process |
| `readonly` | boolean, optional | Open the database read-only for this call |

Each command's entry has `ok`, `error`, `elapsedMs`, `tables` (typed columns, rows keyed by column name) and, for writes, `rowsAppended`. A failed command does not stop the commands after it. The tool call is marked as an error only when every command in it failed, so check each entry's `ok` in a batch.

Each call starts its own gokql process, with the request written to that process's stdin as JSON (gokql's JSON request mode, `cmd/gokql/json_request.go`) and a timeout. Replies over the size limit are refused with a request to narrow the query.

## Build and run

```sh
go build -o gokql ./cmd/gokql
go build -o gokql-mcp ./cmd/gokql-mcp
```

| Flag | Environment | Default |
| --- | --- | --- |
| `-config` | `GOKQL_MCP_CONFIG` | required |
| `-gokql` | `GOKQL_BIN` | `gokql` beside this program, else on PATH |
| `-timeout` | `GOKQL_TIMEOUT` | 60 seconds |
| `-maxkb` | `GOKQL_MAXKB` | 256 KB |

Claude Code:

```sh
claude mcp add --transport stdio gokql -- /home/alex/bin/gokql-mcp -config /home/alex/gokql/gokql-mcp.yaml
```

Claude desktop (`~/.config/Claude/claude_desktop_config.json` on Linux, `~/Library/Application Support/Claude/claude_desktop_config.json` on macOS, under `mcpServers`):

```json
"gokql": {
  "command": "/home/alex/bin/gokql-mcp",
  "args": ["-config", "/home/alex/gokql/gokql-mcp.yaml"]
}
```

The [agent memory quickstart](../../docs/quickstart-agent-memory.md) goes from installing to a first remembered fact.

## Tests

`go test ./cmd/gokql-mcp` builds gokql from this tree and checks a write and read-back with quotes and non-ASCII text, the refused one-bracket-per-row form, read-only entries and requests, an unknown scope, partial and total batch failure, concurrent calls, and invalid configs.
