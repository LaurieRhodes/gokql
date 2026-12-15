# Skills for AI agents

A skill is a procedure an AI agent loads and follows. gokql's skills
give an agent a database discipline for a kind of work, written as
instructions it can act on, with a setup script for the tables and
stored functions it reads through. The skills themselves are in
[skills/](../../skills/README.md), with installation steps; these
pages explain how each one works, with its data model and a worked
session that the test suite runs.

| Skill | What the agent gets |
|---|---|
| [Agent memory](agent-memory.md) | Tasks, findings, decisions and corrections kept across sessions; current state by query; corrections traced to everything that depends on them |
| [Research register](research-register.md) | Claims and the tests run against them; standing derived from independent ways of testing; refuted premises void the tests that assumed them; what to test next |
| [Exploratory reasoning](exploratory-reasoning.md) | Questions whose answer depends on definitions: alternatives as data, every combination tested and kept, doubt on an assumption marking dependent results stale, a frontier of what to check next |
| [Knowledge recall](knowledge-recall.md) | A library of versioned documents, searched by meaning (embeddings) or exact terms, every passage cited by source and lines |
| [Serving knowledge](serving-knowledge.md) | A versioned, dated knowledge base served read-only to chatbots and applications, with stored functions as the contract and citations on every answer |

When none fits, [designing a schema](designing-a-schema.md) sets out
the patterns the five follow, with a worked example and how to write
the skill that goes with a new schema. The [gokql](../../skills/gokql/SKILL.md)
skill gives an agent the same guidance: which skill fits a need, how
to combine them, and how to design a new one.

All the skills share three habits, because they suit how agents work:

- **History is kept.** A change appends a new version of a record, so
  nothing an agent learned is lost to a later mistake, and every
  correction can be audited.
- **Stored functions define the current state.** Agents read through
  the same definitions, so two sessions cannot disagree about what is
  open or believed.
- **Writes are checked.** Through the MCP server every write reports
  how many rows it stored, and each skill has a check to run before a
  session ends.
