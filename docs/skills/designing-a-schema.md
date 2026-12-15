# Designing a schema for an agent

The five skills each give an agent a ready-made schema. When a need
does not fit one of them, design a new schema the same way: their
tables and functions follow a small set of patterns, and those
patterns are what make an agent reliable over many sessions. This page
sets them out, with a small incident register as the example, and
then how to write the skill that goes with a schema.

The short version:

1. Store facts as versioned rows; never change a row.
2. Read every table through a function that picks the latest version.
3. Keep each status to a short, closed list of values.
4. Derive conclusions in functions; do not store them.
5. Keep relationships in an edge table that says why each one holds.
6. Write a function that shows what rests on a record.
7. Write a lint function that lists problems to fix.
8. Give every function a folder and a docstring.
9. Put it all in a setup script that is safe to run again.

## 1. Versioned rows

Every change is a new row with the same key. gokql stamps each row
with the time it arrived (`_TimeReceived`), so the latest row per key
is the current record and the earlier rows are its history. A mistake
is fixed the same way, by writing a corrected row.

Give each table a stable key (`Id`), the columns that describe the
record, a `Source` saying where it came from, and a `SessionId` saying
which session wrote it. Those two make every row auditable.

```kql
.create-merge table Incidents (Id: string, Title: string, Severity: long, Status: string, Owner: string, Source: string, SessionId: string)
```

```kql
.create-merge table Links (EdgeId: string, Src: string, Dst: string, Rel: string, Basis: string, Status: string, SessionId: string)
```

## 2. A latest-version function per table

Agents should never read a table directly: they would see every
version of every record. A function picks the latest row per key, and
every other function reads through it.

```kql
.create-or-alter function with (folder = "incidents", docstring = "Latest row per incident") LatestIncidents() {
    Incidents | summarize arg_max(_TimeReceived, *) by Id
}
```

When a record has a composite key, use it here: the research register
keeps the latest test per `Id, Target`, and knowledge recall keeps
documents by `Key` and `Version`.

## 3. A closed list of values for each status

A status column (`Status`, `Lifecycle`, `Outcome`) is how a record
moves through its life: open, mitigated, closed; active, corrected,
abandoned. Keep each to a few values, list them in the skill, and have
the lint function report any other value, because an agent that
writes "resolved" where the functions expect "closed" silently drops
the record from every view. Withdraw a record by writing it again with
a status such as `retracted`, never by deleting it.

## 4. Conclusions are derived

Store what was observed or decided. Compute what follows from it in
functions: which incidents are open, which findings are current, a
claim's standing, the article in effect today. Two sessions then
cannot disagree about the current state, and fixing one fact updates
every conclusion that depends on it.

```kql
.create-or-alter function with (folder = "incidents", docstring = "Incidents not yet closed, most severe first") OpenIncidents() {
    LatestIncidents() | where Status in ("open", "mitigated") | order by Severity asc, Id asc
}
```

## 5. Relationships in an edge table

Links between records go in their own table: `Src`, `Dst`, a relation
`Rel` from a closed list, a `Basis` saying why the link holds, and a
`Status` of `asserted` or `retracted`. A link is withdrawn by writing
it again as `retracted`, so the record of why it was once believed
stays. A function gives the links in force:

```kql
.create-or-alter function with (folder = "incidents", docstring = "Asserted links, latest row per EdgeId") LiveLinks() {
    Links | summarize arg_max(_TimeReceived, *) by EdgeId | where Status == "asserted"
}
```

## 6. What rests on a record

When a record is corrected or withdrawn, the agent needs to find
everything that depended on it. A graph query over the edge table
does that, through any number of steps. This is the part of the
design that makes the database a truth maintenance system: each
conclusion keeps its reasons, and a broken reason can be traced
forward.

```kql
.create-or-alter function with (folder = "incidents", docstring = "Incidents caused, directly or through others, by the given one") Downstream(id: string) {
    let nodes = LatestIncidents() | project Id, Title;
    LiveLinks()
    | where Rel == "caused-by"
    | make-graph Src --> Dst with nodes on Id
    | graph-match (later)-[e*1..8]->(root)
        where root.Id == id
        project Id = later.Id, Title = later.Title, Steps = array_length(e)
}
```

## 7. A lint function

One function lists everything that needs fixing, one row per problem,
and is empty when the database is consistent. The skill tells the
agent to run it before a session ends. Check the closed lists, links
to records that do not exist, and the rules your domain has.

```kql
.create-or-alter function with (folder = "incidents", docstring = "Problems to fix before a session ends") IncidentLint() {
    let ids = LatestIncidents() | project Id;
    union
        (LatestIncidents() | where Status !in ("open", "mitigated", "closed", "retracted")
           | project Problem = strcat("unknown status \"", Status, "\""), Id),
        (LatestIncidents() | where Status != "retracted" and isempty(Owner)
           | project Problem = "no owner", Id),
        (Links | summarize arg_max(_TimeReceived, *) by EdgeId
           | where Status !in ("asserted", "retracted")
           | project Problem = strcat("link status \"", Status, "\" is neither asserted nor retracted"), Id = EdgeId),
        (LiveLinks() | join kind=leftanti (ids) on $left.Dst == $right.Id
           | project Problem = strcat("link to unknown incident ", Dst), Id = EdgeId)
}
```

## 8. Folders and docstrings

An agent that opens an unfamiliar database starts with
`.show functions`. A folder and a one-line docstring on every function
tell it what the database offers and how its conventions work (what
"open" means, for instance) without reading the bodies. Where other
programs will call the functions, put the ones they may use in a
folder of their own, as serving knowledge does with `api`: that folder
is then the contract, and the rest can change.

## 9. A setup script that can run again

Keep the tables and functions in one `setup.kql`, statements
separated by blank lines, using `.create-merge table` and
`.create-or-alter function` so that running it again changes nothing
and running it after an edit applies the edit. Adding a column later
is `.create-merge` with the new column; earlier rows read it as empty.

## The schema at work

A first session records two incidents and the link between them:

```kql
.set-or-append Incidents <| datatable(Id:string, Title:string, Severity:long, Status:string, Owner:string, Source:string, SessionId:string)
  ["I-1", "Payment API returns errors", 1, "open", "dana", "alert 7731", "s1",
   "I-2", "Checkout times out", 2, "open", "lee", "support ticket 4410", "s1"]
```

```kql
.set-or-append Links <| datatable(EdgeId:string, Src:string, Dst:string, Rel:string, Basis:string, Status:string, SessionId:string)
  ["L-1", "I-2", "I-1", "caused-by", "checkout calls the payment API and times out on its errors", "asserted", "s1"]
```

A later session mitigates the first incident. It reads the latest row,
copies every column and changes only what changed:

```kql
LatestIncidents() | where Id == "I-1" | project Id, Title, Severity, Status, Owner, Source
```

```output
Id    Title                       Severity  Status  Owner  Source
────  ─────                       ────────  ──────  ─────  ──────
I-1   Payment API returns errors  1         open    dana   alert 7731
(1 rows)
```

```kql
.set-or-append Incidents <| datatable(Id:string, Title:string, Severity:long, Status:string, Owner:string, Source:string, SessionId:string)
  ["I-1", "Payment API returns errors", 1, "mitigated", "dana", "alert 7731; failover to the second region", "s2"]
```

The derived views follow, and the history is still there:

```kql
OpenIncidents() | project Id, Status, Severity, Title
```

```output
Id    Status     Severity  Title
────  ──────     ────────  ─────
I-1   mitigated  1         Payment API returns errors
I-2   open       2         Checkout times out
(2 rows)
```

```kql
Incidents | where Id == "I-1" | order by _TimeReceived asc | project Status, Source, SessionId
```

```output
Status     Source                                     SessionId
──────     ──────                                     ─────────
open       alert 7731                                 s1
mitigated  alert 7731; failover to the second region  s2
(2 rows)
```

What else is affected if the payment incident turns out to be
something else?

```kql
Downstream("I-1")
```

```output
Id    Title               Steps
────  ─────               ─────
I-2   Checkout times out  1
(1 rows)
```

And the check before the session ends:

```kql
IncidentLint()
```

```output
Problem  Id
───────  ────
(0 rows)
```

## Decisions each domain makes

The patterns leave a few choices to the schema. Make them deliberately
and write them into the skill, because an agent will not infer them.

**When things happened, and when they were recorded.**
`_TimeReceived` is when a row reached the database, and it picks the
current version of a record. When records describe events (an
inspection, a repair, a payment), they are often entered late or out
of order, so store the date the event happened in a column of its own
and derive anything that depends on order from that column.

**Withdrawing a record that others rest on.** Write the record again
with its withdrawn status and leave its links asserted: they record
what was believed and why, and the "what rests on" function can still
trace from it. Derived views count only records whose status is
valid. Retract a link only when the link itself was wrong, because it
joined the wrong records.

**Which way dependency runs.** The "what rests on" function follows
edges from the dependent record to its basis. Relations named for the
domain often read the other way: an inspection *found* a defect, so
the defect rests on the inspection. Keep the natural names and add a
function that maps each relation to a dependent and a basis, then
traverse that. When the records come from several tables, build the
node list with `union` and a `Kind` column.

```kql no-run
.create-or-alter function with (folder = "maintenance", docstring = "Each link as dependent and basis") DependencyEdges() {
    LiveLinks()
    | extend Dependent = case(Rel == "found", Dst, Rel == "closes", Src, ""),
             Basis = case(Rel == "found", Src, Rel == "closes", Dst, "")
    | where isnotempty(Dependent)
    | project EdgeId, Dependent, Basis, Rel
}
```

**A status that moves back and forth.** When a record changes state
through events (found, repaired, found again), store the events and
derive the state from the latest one that still counts, ordered by
event date. Reopening is then just a new event. Decide how events on
the same date are ordered and choose the safe reading: a defect found
on the day it was repaired stays open.

**Questions as of a date.** Give a function that depends on the date
a parameter, such as `Overdue(asOf: datetime)`, rather than calling
`now()` inside it: the same question can then be asked about any day,
and an answer can be reproduced. The skill tells the agent to pass
today's date. Decide what missing data means (an asset never
inspected is due at once) and say so in the docstring.

## Writing the skill

The schema is half of it; the other half is the `SKILL.md` that tells
an agent how to use it. The five skills share a layout worth copying:

- **A header** in the Agent Skills format: a `name`, and a
  `description` saying when to use the skill.
- **Setup**: how to create the database from `setup.kql`.
- **Reading**: which functions answer which questions, and an
  instruction to read through them.
- **Each write as a procedure**: read the latest row, copy every
  column, change only what changed, and write related rows (the record
  and its links) together. Give the exact `datatable` shape.
- **Rules**: the closed lists of values, how to correct and how to
  withdraw, what never to do (delete, edit derived tables, write
  conclusions as facts).
- **Before a session ends**: run the lint function and fix what it
  lists.

The ready-made skills begin with a `<!-- gokql:setup ... -->` comment.
It is for gokql's own test suite, which runs every skill's commands
against its setup script; a skill of your own does not need it.

Keep destructive maintenance out of the skill an agent works from,
and have agents that only answer questions open the database
read-only. A small model will copy any command it sees in its
instructions.

## Several schemas together

Different kinds of work can share a database, but a separate database
per concern keeps each schema small and lets each be opened read-only
or shared on its own. A `gokql.yaml` beside a database lists the
others, and one query reads across them with `database("name")`; see
[the local cluster](../guide/cluster.md).
