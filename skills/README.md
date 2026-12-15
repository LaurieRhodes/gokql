# Skills

Skills an AI agent loads and follows to use gokql well. Each folder
holds a `SKILL.md` (the procedure, in the Agent Skills format: a
`name` and `description` header, then instructions) and a `setup.kql`
that creates the tables and stored functions the skill uses.

| Skill | For | How it works |
|---|---|---|
| [gokql](gokql/SKILL.md) | Choosing, combining or designing a schema: which skill fits a need, keeping several kinds of work, and the patterns for a new schema when none fits | [docs/skills/designing-a-schema.md](../docs/skills/designing-a-schema.md) |
| [agent-memory](agent-memory/SKILL.md) | Keeping tasks, findings, decisions and corrections across sessions, with sources and dependency links | [docs/skills/agent-memory.md](../docs/skills/agent-memory.md) |
| [research-register](research-register/SKILL.md) | Testing claims, with standing derived from independent lines of evidence and broken premises voiding the tests that assumed them | [docs/skills/research-register.md](../docs/skills/research-register.md) |
| [exploratory-reasoning](exploratory-reasoning/SKILL.md) | Answering questions that depend on definitions: every combination of alternatives generated and tested, with doubt on an assumption marking the results that used it stale | [docs/skills/exploratory-reasoning.md](../docs/skills/exploratory-reasoning.md) |
| [knowledge-recall](knowledge-recall/SKILL.md) | Answering from a library of versioned documents by meaning or exact terms, citing source and lines | [docs/skills/knowledge-recall.md](../docs/skills/knowledge-recall.md) |
| [serving-knowledge](serving-knowledge/SKILL.md) | Publishing a versioned knowledge base read-only over HTTP for chatbots, and answering from it through its published functions with citations | [docs/skills/serving-knowledge.md](../docs/skills/serving-knowledge.md) |

## Installing

Copy a skill's folder into your agent's skills directory. For Claude
Code:

```bash
cp -r skills/agent-memory ~/.claude/skills/
```

Then create the database once with the skill's setup script:

```bash
gokql -db ~/memory/myproject < skills/agent-memory/setup.kql
```

The [agent memory quickstart](../docs/quickstart-agent-memory.md)
walks through the whole path, including the MCP server.

The skills work with the gokql CLI, or, preferably, with the
[gokql MCP server](../cmd/gokql-mcp/README.md), which passes commands
as JSON with no shell quoting and reports `rowsAppended` for every
write.

Every command a `SKILL.md` tells an agent to run is executed by the
test suite, and each `setup.kql` is run twice against a fresh database,
so the skills stay in step with the engine.
