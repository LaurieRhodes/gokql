---
name: gokql
description: Choose, combine or design a gokql database schema for an agent's work. Use when asked to set up gokql for a purpose, to decide which gokql skill fits a need, to keep several kinds of work in gokql, or to design tables and stored functions for a need none of the gokql skills covers.
---

# Using gokql for an agent's work

gokql is a local KQL engine: a database is a directory, writes append,
and stored functions define what the data means. An agent works best
in gokql through a schema with stored functions and a skill that says
how to use them. Five ready-made skills cover common work; for
anything else, design a schema by the same patterns.

## Ready-made skills

| Skill | Use it for |
|---|---|
| `agent-memory` | Tasks, findings, decisions and corrections across sessions, with sources and dependency links |
| `research-register` | Claims and the tests run against them, standing derived from independent ways of testing, refuted premises voiding what assumed them |
| `exploratory-reasoning` | Questions whose answer depends on definitions: every combination of alternatives tested, doubt on an assumption marking dependent results stale |
| `knowledge-recall` | A library of versioned documents, searched by meaning or exact terms, each passage cited by source and lines |
| `serving-knowledge` | A versioned knowledge base published read-only to chatbots and applications through `api` functions |

Each is a folder in the gokql repository (`skills/<name>`) with a
`SKILL.md` and a `setup.kql`; `docs/skills/<name>.md` explains how it
works. If one fits, install and follow it rather than designing a
schema: create the database with `gokql -db <dir> < setup.kql`, then
work from its `SKILL.md`.

If the need is several of these (a project's memory and its research
register, say), keep each in its own database. A `gokql.yaml` beside a
database lists the others, and one query reads across them with
`database("name")`.

## Finding your way in an existing database

Before writing to a database you did not create, learn its schema:

- `.show tables` for the tables.
- `.show functions | project Name, Folder, Parameters, DocString` for
  its stored functions, which encode what "current", "open" and the
  like mean there. Read through them rather than writing your own.
- `.show function F` for a function's body.
- `T | getschema | project ColumnName, ColumnType` before writing to
  `T`: a write must supply every column.

## Designing a schema

When no skill fits, design one with these patterns. The full
explanation, with a worked example, is `docs/skills/designing-a-schema.md`
in the gokql repository.

1. **Versioned rows.** One table per kind of record, with a stable key
   (`Id`), its descriptive columns, `Source` and `SessionId`. A change
   or a fix is a new row with the same key; never delete or edit.
2. **A latest-version function per table**, and every read through it:
   `T | summarize arg_max(_TimeReceived, *) by Id`.
3. **Closed lists of values** for every status column, written in the
   skill and checked by the lint function. Withdraw a record by
   writing it again with a status such as `retracted`.
4. **Derived conclusions.** Store what was observed or decided;
   compute open items, current state and standing in functions.
5. **An edge table** for relationships: `EdgeId, Src, Dst, Rel, Basis,
   Status`, with `Rel` from a closed list, `Basis` saying why, and
   `Status` `asserted` or `retracted`; a function for the live links.
6. **A function for what rests on a record**, using `make-graph` and
   `graph-match` over the edge table, so a correction can be traced to
   everything that depended on it.
7. **A lint function** returning one row per problem (unknown status
   values, links to missing records, domain rules), empty when
   consistent.
8. **A folder and a docstring** on every function. Functions that
   other programs call go in a folder of their own (`api`), which is
   then the contract.
9. **One `setup.kql`**, statements separated by blank lines, using
   `.create-merge table` and `.create-or-alter function`, safe to run
   again.

Then write the skill for it: a header with `name` and `description`;
setup; which function answers which question; each write as a
procedure (read the latest row, copy every column, change only what
changed, write a record and its links together); the closed lists and
how to correct and withdraw; and running the lint function before a
session ends.

## Rules for every schema

- Write many rows per command, in one `datatable`; never two rows with
  the same key in one command.
- Through the gokql MCP server, check `rowsAppended` after every
  write.
- Open a database read-only (`-readonly`, or `readonly` in the MCP
  tool) whenever you only need to read.
- Do not drop tables or delete records unless the user asks.
