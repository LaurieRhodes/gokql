<!-- gokql:setup
@file skills/research-register/setup.kql
-->

# Research register

A claim repeated many times is no better supported than a claim stated
once, and a result obtained under an assumption that later fails proves
nothing. The research-register skill gives an agent a database in which
those two rules are enforced by query: a claim's standing is derived
from the tests that still hold, counted once per independent line of
evidence, and a refuted claim takes with it the force of every test
that assumed it. The skill itself is
[skills/research-register](../../skills/research-register/SKILL.md);
this page explains how it works.

## How it works

- **Claims and tests are separate.** A claim is a statement that can be
  true or false. A test is one result bearing on one claim, recorded
  with its method, its measured result and its source.
- **Support is counted by way, not by number.** Each test names the
  line of evidence it belongs to. Ten reruns of one evaluation share a
  way and count once; an evaluation and a blind human rating count
  twice, because either could have failed where the other passed. Two
  ways make a claim validated; one way leaves it provisional.
- **One valid refutation overturns.** Support does not outweigh a
  decisive result against.
- **Assumptions are recorded, so failures propagate.** A test or a
  claim `rests-on` the claims it assumes. When one of those is refuted,
  the tests resting on it are voided and the claims resting on it are
  questioned, automatically and with the reason recorded.
- **The register says what to test next.** Weakly supported claims are
  ranked by how much depends on them.

Nobody writes a claim's standing, the agent included. It writes tests,
and the functions derive the rest, so the standing can always be traced
to the results behind it.

## The data model

```mermaid
erDiagram
    CLAIMS {
        string Id
        string Kind
        string Statement
        string Status
        string Source
        string SessionId
    }
    TESTS {
        string Id
        string Target
        string Outcome
        string Way
        string Method
        string Result
        string Source
        string SessionId
    }
    LINKS {
        string EdgeId
        string Src
        string Dst
        string Rel
        string Basis
        string Status
        string SessionId
    }
    TESTS }o--|| CLAIMS : "Target"
    LINKS }o--|| CLAIMS : "Dst (rests-on)"
    LINKS }o--o| CLAIMS : "Src"
    LINKS }o--o| TESTS : "Src"
```

| Column | Values |
|---|---|
| `Claims.Kind` | free, for example `hypothesis`, `assumption`, `finding`, `definition`, `decision` |
| `Claims.Status` | `active`, `refuted`, `withdrawn` |
| `Tests.Outcome` | `supports`, `weakens`, `refutes`, `neutral`, `retracted` |
| `Tests.Way` | the independent line of evidence, named by the agent |
| `Links.Rel` | `rests-on` (Src assumes Dst) |
| `Links.Status` | `asserted`, `retracted` |

As in [agent memory](agent-memory.md), nothing is overwritten: a change
is a new row with the same `Id`, and every row carries the
`_TimeReceived` stamp gokql adds.

## How standing is derived

[setup.kql](../../skills/research-register/setup.kql) creates the
tables and these functions:

```mermaid
flowchart LR
    C[(Claims)] --> LC["LatestClaims()"]
    T[(Tests)] --> LT["LatestTests()"]
    L[(Links)] --> LL["LiveLinks()"]
    LL --> P["Premises()"]
    LC --> B["Broken()"]
    P --> V["Validations()"]
    B --> V
    LT --> V
    V --> R["Reach(validOnly)"]
    P --> R
    V --> S["Standing()"]
    R --> S
    S --> Q["Requestion()"]
    R --> A["Affected(id)"]
```

| Function | Returns |
|---|---|
| `Premises()` | every claim or test with each claim it rests on, directly or through others |
| `Broken()` | claims recorded as refuted or withdrawn |
| `Validations()` | every test, with `Valid` false and `VoidBy` naming the broken claims it rests on |
| `Reach(validOnly)` | each claim with every claim whose standing depends on it, through claims or through tests that assume it; with `validOnly`, voided tests are skipped |
| `Standing()` | each claim's derived state, its supporting ways, voided tests, and `Load`: how many claims depend on it |
| `Requestion()` | untested, provisional, undecided and doubted claims, ranked by `(Load + 1) / (1 + Ways)` |
| `Affected(id)` | the claims whose standing depends, or depended before it broke, on `id` |
| `RegisterLint()` | problems to fix before a session ends |

`Standing()` applies its rules in this order, so a refutation outranks
any amount of support:

```mermaid
flowchart TD
    A{"a valid test refutes it?"} -- yes --> O[overturned]
    A -- no --> B{"recorded refuted or withdrawn?"}
    B -- yes --> RW[refuted / withdrawn]
    B -- no --> C{"rests on a broken or overturned claim?"}
    C -- yes --> Q[questioned]
    C -- no --> D{"valid support from how many ways?"}
    D -- "2 or more" --> V[validated]
    D -- 1 --> P[provisional]
    D -- 0 --> E{"valid weakening?"}
    E -- yes --> DB[doubted]
    E -- no --> F{"neutral results?"}
    F -- yes --> U["tested, undecided"]
    F -- no --> UT[untested]
```

## A worked session

An agent is asked whether reranking retrieved passages improves the
accuracy of a support assistant, and whether to ship it. It records the
hypothesis, the decision that would rest on it, and the two assumptions
its offline evaluation relies on:

```kql
.set-or-append Claims <| datatable(Id:string, Kind:string, Statement:string, Status:string, Source:string, SessionId:string)
  ["C-1", "hypothesis", "Reranking improves answer accuracy on support questions", "active", "", "s1",
   "C-2", "assumption", "The evaluation questions were not used in tuning", "active", "dataset card v3", "s1",
   "C-3", "assumption", "The gold answers in the evaluation set are correct", "active", "dataset card v3", "s1",
   "C-4", "decision", "Ship reranking to the production assistant", "active", "", "s1"]
```

It runs the offline evaluation twice with different seeds, and arranges
a blind comparison by three raters:

```kql
.set-or-append Tests <| datatable(Id:string, Target:string, Outcome:string, Way:string, Method:string, Result:string, Source:string, SessionId:string)
  ["X-1", "C-1", "supports", "offline-eval", "500 questions, seed 1", "accuracy 71% -> 78%", "run 88", "s1",
   "X-2", "C-1", "supports", "offline-eval", "500 questions, seed 2", "accuracy 70% -> 77%", "run 89", "s1",
   "X-3", "C-1", "supports", "human-rating", "3 raters, 120 blind pairs", "reranked preferred 64%", "rating sheet 12", "s1"]
```

Both evaluation runs assume the two dataset claims, and the decision
rests on the hypothesis:

```kql
.set-or-append Links <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["L-1", "X-1", "C-2", "rests-on", "", "asserted", "s1",
   "L-2", "X-1", "C-3", "rests-on", "", "asserted", "s1",
   "L-3", "X-2", "C-2", "rests-on", "", "asserted", "s1",
   "L-4", "X-2", "C-3", "rests-on", "", "asserted", "s1",
   "L-5", "C-4", "C-1", "rests-on", "", "asserted", "s1"]
```

Three supporting tests, but two ways:

```kql
Standing()
| project Id, Derived, Ways, Voided, Load
```

```output
Id    Derived    Ways  Voided  Load
────  ───────    ────  ──────  ────
C-1   validated  2     0       1
C-2   untested   0     0       2
C-3   untested   0     0       2
C-4   untested   0     0       0
(4 rows)
```

The hypothesis is validated. Its weakest point is not the hypothesis
itself but the untested assumptions under it, and the register ranks
them first because two claims depend on each:

```kql
Requestion()
```

```output
Score  Id    Derived   Ways  Load  Statement
─────  ────  ───────   ────  ────  ─────────
3      C-2   untested  0     2     The evaluation questions were not used in tuning
3      C-3   untested  0     2     The gold answers in the evaluation set are correct
1      C-4   untested  0     0     Ship reranking to the production assistant
(3 rows)
```

### A premise fails

The agent tests the first assumption by matching the evaluation
questions against the tuning data, and finds an overlap. It records the
refuting test and marks the assumption refuted:

```kql
.set-or-append Tests <| datatable(Id:string, Target:string, Outcome:string, Way:string, Method:string, Result:string, Source:string, SessionId:string)
  ["X-4", "C-2", "refutes", "overlap-check", "exact and near-duplicate match against the tuning set", "41 of 500 evaluation questions appear in tuning", "overlap report 3", "s2"]
```

```kql
.set-or-append Claims <| datatable(Id:string, Kind:string, Statement:string, Status:string, Source:string, SessionId:string)
  ["C-2", "assumption", "The evaluation questions were not used in tuning", "refuted", "dataset card v3", "s2"]
```

The evaluation runs assumed it, so they are voided, with the reason:

```kql
Validations()
| where not(Valid)
| project Id, Target, Way, VoidBy
```

```output
Id    Target  Way           VoidBy
────  ──────  ────          ──────
X-1   C-1     offline-eval  ["C-2"]
X-2   C-1     offline-eval  ["C-2"]
(2 rows)
```

and the hypothesis falls back to the one way that did not depend on
the leaked questions:

```kql
Standing()
| project Id, Derived, Ways, Voided
```

```output
Id    Derived      Ways  Voided
────  ───────      ────  ──────
C-1   provisional  1     2
C-2   overturned   0     0
C-3   untested     0     0
C-4   untested     0     0
(4 rows)
```

The decision to ship is not questioned, because the hypothesis it rests
on is still provisionally supported, but `Affected("C-2")` shows that
both depended on the broken assumption:

```kql
Affected("C-2")
```

```output
Id    Statement
────  ─────────
C-1   Reranking improves answer accuracy on support questions
C-4   Ship reranking to the production assistant
(2 rows)
```

```mermaid
flowchart RL
    X1["X-1 offline-eval<br/>voided"] -- tests --> C1["C-1 reranking helps<br/>provisional"]
    X2["X-2 offline-eval<br/>voided"] -- tests --> C1
    X3["X-3 human-rating"] -- tests --> C1
    X1 -- rests-on --> C2["C-2 no tuning overlap<br/>overturned"]
    X2 -- rests-on --> C2
    X1 -- rests-on --> C3["C-3 gold answers correct"]
    X2 -- rests-on --> C3
    X4["X-4 overlap-check<br/>refutes"] -- tests --> C2
    C4["C-4 ship it"] -- rests-on --> C1
```

### Retesting without the broken premise

The agent removes the overlapping questions and reruns the evaluation.
The new run rests on a new assumption about the reduced set, not on the
refuted one:

```kql
.set-or-append Claims <| datatable(Id:string, Kind:string, Statement:string, Status:string, Source:string, SessionId:string)
  ["C-5", "assumption", "The 459 questions left after removing overlaps were not used in tuning", "active", "overlap report 3", "s2"]
```

```kql
.set-or-append Tests <| datatable(Id:string, Target:string, Outcome:string, Way:string, Method:string, Result:string, Source:string, SessionId:string)
  ["X-5", "C-1", "supports", "offline-eval", "459 deduplicated questions, seed 1", "accuracy 68% -> 73%", "run 95", "s2"]
```

```kql
.set-or-append Links <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["L-6", "X-5", "C-5", "rests-on", "", "asserted", "s2",
   "L-7", "X-5", "C-3", "rests-on", "", "asserted", "s2"]
```

```kql
Standing()
| project Id, Derived, Ways, Voided, Load
```

```output
Id    Derived     Ways  Voided  Load
────  ───────     ────  ──────  ────
C-1   validated   2     2       1
C-2   overturned  0     0       0
C-3   untested    0     0       2
C-4   untested    0     0       0
C-5   untested    0     0       2
(5 rows)
```

The hypothesis is validated again, on a smaller effect, and the two
voided runs stay in the history. What to test next is now the two
assumptions the whole result depends on:

```kql
Requestion()
```

```output
Score  Id    Derived   Ways  Load  Statement
─────  ────  ───────   ────  ────  ─────────
3      C-3   untested  0     2     The gold answers in the evaluation set are correct
3      C-5   untested  0     2     The 459 questions left after removing overlaps were not used in tuning
1      C-4   untested  0     0     Ship reranking to the production assistant
(3 rows)
```

### Ending a session

```kql
RegisterLint()
```

```output
Problem  Id
───────  ────
(0 rows)
```

It lists claim statuses and test outcomes outside the vocabulary,
tests with no way or source, tests of unknown claims, and links from or
to unknown ids.

## Choosing ways

The register is only as good as its `Way` labels. Two tests are
different ways when they could fail independently: different methods,
different data, different people. Reruns with new seeds, the same
evaluation on an overlapping sample, or the same rater a second time
are one way. When in doubt, use one way; a claim wrongly shown as
provisional costs a retest, while one wrongly shown as validated costs
a wrong decision.

## Limits

- Standing is a count of independent support and a test for decisive
  refutation, not a probability. A claim with two weak supporting ways
  is validated; a strong single way is provisional.
- A weakening result does not lower a validated claim. It shows in
  `DoubtWays`, for the agent or a person to weigh.
- `Reach` follows dependencies through claims and through one level
  of tests: a claim resting on a claim whose own tests assume a third.
  Longer chains through several tests are not followed.
- A refuting test only voids other tests once the refuted claim is
  recorded with `Status = "refuted"`; the skill makes that a rule.

## Installing the skill

Copy [skills/research-register](../../skills/research-register) into
your agent's skills directory (for Claude Code, `~/.claude/skills/`)
and create the database with its setup script:

```bash
gokql -db ~/registers/myproject -discover < skills/research-register/setup.kql
```

Use it through the [gokql MCP server](../../cmd/gokql-mcp/README.md)
or the CLI. A register and an [agent memory](agent-memory.md) can be
separate databases queried together with `database()` (see
[the local cluster](../guide/cluster.md)).

## See also

- [The skill](../../skills/research-register/SKILL.md) and its [setup script](../../skills/research-register/setup.kql)
- [Agent memory](agent-memory.md): tasks and findings across sessions
- [Research knowledge graphs](../use-cases/research-graphs.md) and [exploratory reasoning](../use-cases/exploratory-reasoning.md): the same ideas queried as graphs and generated from varied definitions
