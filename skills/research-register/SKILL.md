---
name: gokql-research-register
description: Keep a register of claims and the tests run against them in a gokql database, where a claim's standing is derived from independent lines of evidence and a broken premise voids the tests that assumed it. Use when testing hypotheses or assumptions, recording a test result, judging how well supported a claim is, finding what a refuted claim undermines, or choosing what to test next.
---

<!-- gokql:setup
@file skills/research-register/setup.kql
-->

# Research register in gokql

The register is one gokql database of claims, tests and links. Nobody
writes a claim's standing: stored functions derive it from the tests
that still hold. Support counts once per independent way of testing, a
valid refutation overturns, and a test that rests on a refuted claim no
longer counts. Background reading, not needed to use this skill:
`docs/skills/research-register.md` in the gokql repository.

## Running commands

**With the gokql MCP tool** (preferred): call `gokql_query` with
`scope` (the database name) and `csl` (one command, or an array of
commands run in order). Pass KQL as it is, with no shell quoting. Each
command's reply has `ok`, `error`, `tables` (rows keyed by column), and
`rowsAppended` for writes. In a batch, check every entry's `ok`.

**With the CLI**: `gokql -db /abs/path -mode json -e '<command>'`.
Several commands: put them in a file separated by blank lines and run
`gokql -db /abs/path < file.kql`; the replies come back in the same
order, one per command. A write's reply has a `RowsAppended` column. Add `-readonly` when only reading.

## First use

Run every statement in `setup.kql` (beside this file) once. It is safe
to run again.

## The model

- A **claim** is anything that can be true or false: a hypothesis, an
  assumption a method relies on, a finding, a definition, a decision
  that rests on others.
- A **test** is one result bearing on one claim: `supports`, `weakens`,
  `refutes` or `neutral`. Use `refutes` when the result shows the claim
  false as stated (an assumption that two things match, and they do
  not); `weakens` when it counts against the claim without showing it
  false (the effect is smaller than claimed, or the evidence is
  indirect). Its **`Way`** names the independent line of
  evidence it belongs to (`offline-eval`, `human-rating`,
  `field-survey`, `second-dataset`). Reruns, seeds and variants of the
  same method share a `Way`; a `Way` counts only if a different method
  or independent data could have failed where the other passed.
- A **link** `Src rests-on Dst` records that a claim or a test assumes
  the claim `Dst`. Record the assumptions a test relies on: they are
  what can void it later.
- A claim's `Source` says where it comes from (a document, a dataset
  card, a person). An assumption or hypothesis nobody has stated
  anywhere may leave it empty.

`Standing()` derives each claim's state:

| Derived | Meaning |
|---|---|
| `overturned` | a valid test refutes it |
| `refuted`, `withdrawn` | recorded so |
| `questioned` | it rests, directly or through others, on a claim that is overturned, refuted or withdrawn |
| `validated` | valid support from two or more ways |
| `provisional` | valid support from one way |
| `doubted` | no valid support, valid weakening |
| `tested, undecided` | only neutral results |
| `untested` | no valid tests |

## Rules

1. **Never update in place, never delete.** A change is a new row with
   the same `Id` (for tests, the same `Id` and `Target`). Do not use
   `.drop`, `.delete` or `.set-or-replace`.
2. **Read through the functions** (`LatestClaims()`, `LatestTests()`,
   `LiveLinks()`, `Standing()`), never the base tables, except to see
   history.
3. **To change a record, read its latest row first** and copy every
   column, changing only what changed.
4. **Never write a claim's standing.** Write the test; `Standing()`
   follows. A claim's `Status` is only `active`, `refuted` or
   `withdrawn`.
5. **Every test has a `Way` and a `Source`** (run, file and page, URL),
   and its `Result` states what was measured, with the number. Choose
   `Way` honestly: a second seed is not a second way.
6. **When a valid test refutes a claim, also write the claim again with
   `Status = "refuted"`.** `Standing()` shows the claim as overturned
   from the test alone, but only the recorded status voids the tests
   and questions the claims that rest on it.
7. **Write in batches, all rows in one bracket**:
   `datatable(...)[row1 values..., row2 values...]`. `[...],[...]` is
   rejected. Check the rows written (`rowsAppended` with the MCP tool,
   `RowsAppended` with the CLI) equal the rows sent.
8. **New links have `Status = "asserted"`**. Retract by writing the same
   `EdgeId` with `Status = "retracted"`. Retract a test by writing it
   again with `Outcome = "retracted"`.
9. **`SessionId`** on every row, short and unique (`s1214a`). **Ids**:
   `<C|X|L>-<SessionId>-<n>` (`X-s1214a-3`) are unique without querying.
   Do not write `_TimeReceived`; gokql stamps it.

## Start of a session

```kql
Standing()
| where Derived in ("overturned", "questioned")
| project Id, Derived, QuestionedBy, Statement
```

```kql
Requestion()
| take 10
```

`Requestion()` ranks claims that are untested or weakly supported by
how much depends on them: test from the top.

## Recording a claim and a test

A hypothesis, an assumption the test relies on, the test, and the link:

```kql
.set-or-append Claims <| datatable(Id:string, Kind:string, Statement:string, Status:string, Source:string, SessionId:string)
  ["C-s1214a-1", "hypothesis", "Caching cuts median page load below 1 s", "active", "", "s1214a",
   "C-s1214a-2", "assumption", "The load test traffic matches production", "active", "traffic model v2", "s1214a"]
```

```kql
.set-or-append Tests <| datatable(Id:string, Target:string, Outcome:string, Way:string, Method:string, Result:string, Source:string, SessionId:string)
  ["X-s1214a-1", "C-s1214a-1", "supports", "load-test", "10 min, 200 users", "median 0.82 s (was 1.6 s)", "run 14", "s1214a"]
```

```kql
.set-or-append Links <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["L-s1214a-1", "X-s1214a-1", "C-s1214a-2", "rests-on", "the load test replays the traffic model", "asserted", "s1214a"]
```

```kql
Standing() | where Id == "C-s1214a-1" | project Derived, Ways
```

```output
Derived      Ways
───────      ────
provisional  1
(1 rows)
```

One way is provisional. A second, independent way (production
measurements, a different tool) is what validates it.

## When a claim breaks

1. Write the refuting test, then the claim again with
   `Status = "refuted"`.
2. `Affected("<Id>")` lists the claims whose standing depended on it,
   through other claims or through tests that assumed it.
3. `Validations() | where not(Valid)` lists the tests it voided and
   why (`VoidBy`).
4. Review each affected claim: retest it in a way that does not rest on
   the broken claim, or tell the user.

A test whose premise later breaks stays in the history and stops
counting; do not retract it.

## End of a session

```kql
RegisterLint()
```

It lists bad statuses and outcomes, tests with no `Way` or `Source`,
tests of unknown claims, and links to unknown ids. Fix each.
