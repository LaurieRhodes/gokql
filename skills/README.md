# Skills

Skills an AI agent loads and follows to use gokql well. Each folder
holds a `SKILL.md` (the procedure, in the Agent Skills format: a
`name` and `description` header, then instructions) and a `setup.kql`
that creates the tables and stored functions the skill uses.

| Skill | For | How it works |
|---|---|---|
| [agent-memory](agent-memory/SKILL.md) | Keeping tasks, findings, decisions and corrections across sessions, with sources and dependency links | [docs/skills/agent-memory.md](../docs/skills/agent-memory.md) |
| [research-register](research-register/SKILL.md) | Testing claims, with standing derived from independent lines of evidence and broken premises voiding the tests that assumed them | [docs/skills/research-register.md](../docs/skills/research-register.md) |

## Installing

Copy a skill's folder into your agent's skills directory. For Claude
Code:

```bash
cp -r skills/agent-memory ~/.claude/skills/
```

Then create the database once with the skill's setup script:

```bash
gokql -db ~/memory/myproject -discover < skills/agent-memory/setup.kql
```

The skills work with the gokql CLI, or, preferably, with the
[gokql MCP server](../cmd/gokql-mcp/README.md), which passes commands
as JSON with no shell quoting and reports `rowsAppended` for every
write.

Every command a `SKILL.md` tells an agent to run is executed by the
test suite, and each `setup.kql` is run twice against a fresh database,
so the skills stay in step with the engine.
