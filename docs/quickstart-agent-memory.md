<!-- gokql:setup
@file skills/agent-memory/setup.kql
-->

# Quickstart: agent memory

This page takes you from nothing to an AI agent that keeps what it
learns between sessions. It installs gokql, creates a memory database,
connects it to the agent through the MCP server, and loads the
[agent-memory skill](../skills/agent-memory/SKILL.md) that tells the
agent how to use it. Allow about ten minutes.

You need Linux or macOS (on Windows, WSL2) and an agent that can use
MCP servers, such as Claude Code or Claude desktop.

## 1. Install

Download `gokql` and `gokql-mcp` for your platform from
[Releases](https://github.com/LaurieRhodes/gokql/releases) and put
both in one directory on your `PATH`, or install them with Go:

```bash
go install github.com/LaurieRhodes/gokql/cmd/gokql@latest
go install github.com/LaurieRhodes/gokql/cmd/gokql-mcp@latest
gokql -version
```

## 2. Create the memory database

A database is a directory. The skill's setup script creates its
tables and stored functions, and is safe to run again:

```bash
git clone https://github.com/LaurieRhodes/gokql.git
mkdir -p ~/gokql
gokql -db ~/gokql/memory < gokql/skills/agent-memory/setup.kql
gokql -db ~/gokql/memory -e '.show tables | project TableName, Rows'
```

The last command lists three empty tables: `Edges`, `Findings` and
`Tasks`.

## 3. Tell the MCP server where the database is

The MCP server reaches only the databases listed in its config file.
Paths must be absolute:

```yaml
# ~/gokql/gokql-mcp.yaml
databases:
  - name: memory
    path: /home/alex/gokql/memory
```

## 4. Register the server with your agent

Claude Code:

```bash
claude mcp add --transport stdio gokql -- "$(command -v gokql-mcp)" -config ~/gokql/gokql-mcp.yaml
```

Claude desktop: add this under `mcpServers` in
`claude_desktop_config.json` (`~/.config/Claude/` on Linux,
`~/Library/Application Support/Claude/` on macOS), then restart it:

```json
"gokql": {
  "command": "/home/alex/go/bin/gokql-mcp",
  "args": ["-config", "/home/alex/gokql/gokql-mcp.yaml"]
}
```

Any other MCP client that starts a local (stdio) server takes the same
command and arguments. The agent now has one tool, `gokql_query`,
which takes a database name (`scope`) and KQL (`csl`);
[the MCP server page](../cmd/gokql-mcp/README.md) has its flags and
reply format.

## 5. Give the agent the skill

The skill is the procedure the agent follows: which tables hold what,
how a record is changed, and what to read at the start of a session.
For Claude Code:

```bash
cp -r gokql/skills/agent-memory ~/.claude/skills/
```

For an agent without skills, put the text of
[SKILL.md](../skills/agent-memory/SKILL.md) in its system prompt or
project instructions.

## 6. First session

Ask the agent to remember something:

> Use the memory database. Remember that releases are cut on
> Thursdays; I have decided this.

Following the skill, the agent writes a finding. This is the command
it sends through `gokql_query`:

```kql
.set-or-append Findings <| datatable(Id:string, Kind:string, Claim:string, Confidence:string, Lifecycle:string, Project:string, Source:string, SessionId:string)
  ["F-s1215a-1", "constraint", "Releases are cut on Thursdays", "locked", "active", "demo", "user, 2026-12-15", "s1215a"]
```

## 7. A later session

Start a new conversation, which knows nothing of the first, and ask
what the agent knows about releases. The skill has it read the
findings you confirmed before it does anything else:

```kql
CurrentFindings()
| where Confidence == "locked"
| project Id, Claim, Source
```

```output
Id          Claim                          Source
────        ─────                          ──────
F-s1215a-1  Releases are cut on Thursdays  user, 2026-12-15
(1 rows)
```

You can read the same thing yourself at any time, without the agent
and without risk of changing anything:

```bash
gokql -db ~/gokql/memory -readonly -mode jsonl -e 'CurrentFindings() | project Id, Claim, Source'
```

## Next

- [Agent memory](skills/agent-memory.md): the data model, corrections
  and how a correction is traced to everything that depended on it
- [The other skills](skills/README.md): a research register,
  exploratory reasoning, a document library and a served knowledge base
- [Security](guide/security.md): read-only databases and what an agent
  can reach
- More databases: add entries to `gokql-mcp.yaml`; mark any the agent
  should only read with `readonly: true`
