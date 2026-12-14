<!-- gokql:setup
@file skills/exploratory-reasoning/setup.kql
-->

# Exploratory reasoning

Many questions have no single answer until their terms are defined.
"Did errors rise after the release?" depends on what counts as an
error, which traffic is counted, and what the release is compared
against, and each choice brings an assumption with it. The
exploratory-reasoning skill gives an agent a database in which those
choices are data: every combination is generated, tested and kept, and
when an assumption falls into doubt, the results that rested on it are
marked stale. The skill itself is
[skills/exploratory-reasoning](../../skills/exploratory-reasoning/SKILL.md);
this page explains how it works.

## How it works

- **Definitions are data.** A question is a *family*. Each choice the
  answer depends on is an *axis* with alternative *values*, and each
  value has a prior (how expected it is) and, optionally, the
  assumption it brings.
- **Every combination is a variant.** `Combinations()` generates them
  for any number of axes. Adding a value adds only the new
  combinations.
- **One test, every variant.** The agent writes one test function for
  the family, which computes a result from each variant's definitions.
  Every result is kept, refuted ones included, so the record shows what
  was ruled out as well as what fits.
- **Doubt propagates.** An assumption put in doubt makes every result
  resting on it stale, whatever its verdict.
- **The record says what to do next**: which variants are untested,
  which assumptions the most live results rest on, which results need
  re-testing.

## The data model

```mermaid
erDiagram
    AXES {
        string Family
        string Axis
        string Value
        real Prior
        string Assumes
        string Status
        string Note
        string SessionId
    }
    ASSUMPTIONS {
        string Id
        string Statement
        string Status
        string Source
        string SessionId
    }
    RESULTS {
        string Id
        string Family
        string Signature
        dynamic Def
        real Prior
        dynamic Assumes
        string Verdict
        real Score
        string Metric
        string Method
        string Source
        string SessionId
    }
    AXES }o--o| ASSUMPTIONS : "Assumes"
    RESULTS }o--o{ ASSUMPTIONS : "Assumes (list)"
    AXES }|--o{ RESULTS : "one value per axis, in Signature"
```

A variant's `Id` is its family and signature, `err:errors=5xx;traffic=all`,
so it is the same whenever it is generated. A result copies the
variant's definitions, prior and assumptions, so it stays readable if
an axis value is later dropped.

| Column | Values |
|---|---|
| `Axes.Status` | `active`, `dropped` |
| `Assumptions.Status` | `unverified`, `verified`, `in-doubt`, `refuted` |
| `Results.Verdict` | `supports`, `weakens`, `refutes`, `neutral`, `retracted` |

## The loop

```mermaid
flowchart LR
    AX[(Axes)] --> C["Combinations(family)"] --> P["Pending(family)"]
    P --> T["the family's test function"]
    D[(data)] --> T
    T -- ".set-or-append" --> R[(Results)]
    R --> E["Effective()"]
    AS[(Assumptions)] --> E
    E --> RG["Region()"]
    E --> S["Surprise()"]
    E --> F["Frontier()"]
    P --> F
    F -. "new values, changed assumptions" .-> AX
    F -.-> AS
```

`Combinations()` works for any number of axes: it counts the
combinations, numbers them, and picks each axis's value from the
number, as digits of a number in mixed radix are picked. The agent
never writes a join per axis.

## A worked session

After a release, an alert says errors have risen. An agent is asked
whether the release made things worse. The request log, summarised by
period and by whether the client is flagged as a bot:

```kql
.set-or-append Requests <| datatable(Period:string, Bot:bool, Total:long, Errors5xx:long, Timeouts:long)
  ["before", false, 10000, 50, 40,
   "before", true, 4000, 10, 5,
   "after", false, 10000, 52, 120,
   "after", true, 6000, 70, 10]
```

### The definitions

Two choices decide the answer: whether client timeouts count as
errors, and whether automated traffic is counted. Counting timeouts
assumes they were logged the same way before and after; separating
people from bots assumes the bot flag is reliable:

```kql
.set-or-append Assumptions <| datatable(Id:string, Statement:string, Status:string, Source:string, SessionId:string)
  ["A-TIMEOUTS", "Timeouts were logged the same way before and after the release", "unverified", "", "s1",
   "A-BOTFLAG", "The bot flag separates automated traffic reliably", "unverified", "", "s1"]
```

```kql
.set-or-append Axes <| datatable(Family:string, Axis:string, Value:string, Prior:real, Assumes:string, Status:string, Note:string, SessionId:string)
  ["err", "errors", "5xx", 0.6, "", "active", "server errors only", "s1",
   "err", "errors", "5xx+timeouts", 0.4, "A-TIMEOUTS", "active", "server errors and client timeouts", "s1",
   "err", "traffic", "all", 0.5, "", "active", "", "s1",
   "err", "traffic", "humans", 0.5, "A-BOTFLAG", "active", "requests without the bot flag", "s1"]
```

```kql
Combinations("err")
| project Signature, Prior, Assumes
```

```output
Signature                           Prior  Assumes
─────────                           ─────  ───────
errors=5xx;traffic=all              0.3    []
errors=5xx+timeouts;traffic=all     0.2    ["A-TIMEOUTS"]
errors=5xx;traffic=humans           0.3    ["A-BOTFLAG"]
errors=5xx+timeouts;traffic=humans  0.2    ["A-TIMEOUTS","A-BOTFLAG"]
(4 rows)
```

### The test

For each variant, the test compares the error rate after the release
with the rate before, under that variant's definitions. A ratio of 1.2
or more supports a rise, up to 1.05 refutes it, and between them
weakens it. The function reads `Pending("err")`, so it only ever
computes untested variants, and it returns rows in the shape of
`Results`:

```kql
.create-or-alter function TestErrorRise() {
    let p = Pending("err");
    p
    | extend Errors = tostring(Def.errors), Traffic = tostring(Def.traffic), k = 1
    | join kind=inner (Requests | extend k = 1) on k
    | where Traffic == "all" or (Traffic == "humans" and not(Bot)) or (Traffic == "bots" and Bot)
    | extend E = iff(Errors == "5xx", Errors5xx, Errors5xx + Timeouts)
    | summarize Before = 1.0 * sumif(E, Period == "before") / sumif(Total, Period == "before"),
                After = 1.0 * sumif(E, Period == "after") / sumif(Total, Period == "after") by Id
    | extend Ratio = round(After / Before, 2)
    | join kind=inner (p) on Id
    | project Id, Family, Signature, Def, Prior, Assumes,
              Verdict = case(Ratio >= 1.2, "supports", Ratio > 1.05, "weakens", "refutes"),
              Score = Ratio, Metric = "error rate after / before", Method = "TestErrorRise()",
              Source = "Requests, release week", SessionId = "s1"
}
```

```kql
.set-or-append Results <| TestErrorRise()
```

```kql
Effective()
| project Signature, Verdict, Score
| order by Signature asc
```

```output
Signature                           Verdict   Score
─────────                           ───────   ─────
errors=5xx+timeouts;traffic=all     supports  2.1
errors=5xx+timeouts;traffic=humans  supports  1.91
errors=5xx;traffic=all              supports  1.78
errors=5xx;traffic=humans           refutes   1.04
(4 rows)
```

Three definitions show a rise; one does not. Server errors seen by
people barely changed, and the rise in server errors appears only when
bot traffic is counted:

```kql
Region("err", "errors=5xx")
```

```output
Variants  Effective               MinScore  MaxScore
────────  ─────────               ────────  ────────
2         ["supports","refutes"]  1.04      1.78
(1 rows)
```

The other rise, for people, depends on counting timeouts, so the
assumption about timeouts now carries most of the conclusion:

```kql
Frontier("err")
```

```output
Priority  Action  Target      Leverage  Detail
────────  ──────  ──────      ────────  ──────
2         verify  A-TIMEOUTS  2         Timeouts were logged the same way before and after the release
2         verify  A-BOTFLAG   1         The bot flag separates automated traffic reliably
(2 rows)
```

### An assumption falls into doubt

The agent reads the release notes and finds that the release lowered
the client timeout from 30 seconds to 10. Requests that used to finish
slowly now time out, so timeouts before and after are not comparable.
It records that against the assumption:

```kql
.set-or-append Assumptions <| datatable(Id:string, Statement:string, Status:string, Source:string, SessionId:string)
  ["A-TIMEOUTS", "Timeouts were logged the same way before and after the release", "in-doubt", "release notes: client timeout lowered from 30 s to 10 s", "s2"]
```

Every result that counted timeouts is now stale:

```kql
Effective()
| project Signature, Verdict, Effective, BrokenPremises
| order by Signature asc
```

```output
Signature                           Verdict   Effective  BrokenPremises
─────────                           ───────   ─────────  ──────────────
errors=5xx+timeouts;traffic=all     supports  stale      ["A-TIMEOUTS"]
errors=5xx+timeouts;traffic=humans  supports  stale      ["A-TIMEOUTS"]
errors=5xx;traffic=all              supports  supports   []
errors=5xx;traffic=humans           refutes   refutes    []
(4 rows)
```

The only rise that does not rest on the doubtful assumption is in
server errors with bot traffic included.

### Adding a definition

If the rise is in bot traffic, it should show on bots alone. The agent
adds a value to the traffic axis; the bot flag assumption comes with
it:

```kql
.set-or-append Axes <| datatable(Family:string, Axis:string, Value:string, Prior:real, Assumes:string, Status:string, Note:string, SessionId:string)
  ["err", "traffic", "bots", 0.2, "A-BOTFLAG", "active", "requests with the bot flag", "s2"]
```

Two new variants are pending; the same command tests only them:

```kql
Pending("err")
| project Signature
```

```output
Signature
─────────
errors=5xx;traffic=bots
errors=5xx+timeouts;traffic=bots
(2 rows)
```

```kql
.set-or-append Results <| TestErrorRise()
```

```kql
Region("err", "traffic=bots")
```

```output
Variants  Effective             MinScore  MaxScore
────────  ─────────             ────────  ────────
2         ["supports","stale"]  3.56      4.67
(1 rows)
```

Server errors on bot traffic rose more than fourfold. The variant that
also counts timeouts rose too, but it rests on the doubtful assumption
and is stale. The bot variant is the least expected of the supported
results:

```kql
Surprise("err")
```

```output
Signature                Prior  Score  Surprise
─────────                ─────  ─────  ────────
errors=5xx;traffic=bots  0.12   4.67   0.6
errors=5xx;traffic=all   0.3    1.78   0
(2 rows)
```

The answer the exploration gives is narrower than the alert: the
release raised server errors for automated clients, not for people;
the apparent rise for people comes from the shorter timeout. That
answer rests on the bot flag, so verifying it comes first; checking the
timeout logging would settle the three stale results, which re-testing
alone cannot:

```kql
Frontier("err")
```

```output
Priority  Action   Target                              Leverage  Detail
────────  ──────   ──────                              ────────  ──────
2         verify   A-BOTFLAG                           3         The bot flag separates automated traffic reliably
2         verify   A-TIMEOUTS                          3         Timeouts were logged the same way before and after the release
3         re-test  errors=5xx+timeouts;traffic=all     0         rests on A-TIMEOUTS: settle the assumption, or retract and rerun with a test that avoids it
3         re-test  errors=5xx+timeouts;traffic=bots    0         rests on A-TIMEOUTS: settle the assumption, or retract and rerun with a test that avoids it
3         re-test  errors=5xx+timeouts;traffic=humans  0         rests on A-TIMEOUTS: settle the assumption, or retract and rerun with a test that avoids it
(5 rows)
```

A finding chosen as the best of many should be reported with the
number of variants tried:

```kql
Region("err", "")
```

```output
Variants  Effective                       MinScore  MaxScore
────────  ─────────                       ────────  ────────
6         ["supports","stale","refutes"]  1.04      4.67
(1 rows)
```

### Ending a session

```kql
ExploreLint()
```

```output
Problem  Id
───────  ────
(0 rows)
```

## Writing a good test

- **Decide thresholds before running.** Choosing them after seeing the
  scores lets the result pick the definition.
- **Test what the variant says, and only that.** The test reads the
  definitions from `Def` and nothing else should differ between
  variants.
- **Include definitions you expect to fail.** A refuted region is
  information, and an unexpected value that fits is what exploring is
  for.
- **Put the data's assumptions on axis values**, so that a doubt
  reaches exactly the results that used them.

## Installing the skill

Copy [skills/exploratory-reasoning](../../skills/exploratory-reasoning)
into your agent's skills directory (for Claude Code, `~/.claude/skills/`)
and create the database with its setup script:

```bash
gokql -db ~/explore/myquestion -discover < skills/exploratory-reasoning/setup.kql
```

Use it through the [gokql MCP server](../../cmd/gokql-mcp/README.md)
or the CLI. A finding the exploration settles can be carried into a
[research register](research-register.md) as a claim, where a second,
independent way of testing it decides whether it is validated.

## See also

- [The skill](../../skills/exploratory-reasoning/SKILL.md) and its [setup script](../../skills/exploratory-reasoning/setup.kql)
- [Research register](research-register.md): claims and independent tests
