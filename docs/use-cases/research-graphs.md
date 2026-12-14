# Research knowledge graphs

<!-- gokql:setup
.set-or-append Claims <| datatable(Id:string, Text:string, Kind:string, Confidence:string)
  ["C1", "The pack failed from overheating", "hypothesis", "hypothesis",
   "C2", "The pack failed from a manufacturing defect", "hypothesis", "hypothesis",
   "C3", "Peak cell temperature reached 61 C", "measurement", "tested",
   "C4", "The thermal model predicts 60.4 C at full load", "computation", "tested",
   "C5", "Separator damage is confined to one cell", "observation", "tested",
   "C6", "The damaged cell is from production lot 7", "observation", "tested"]

.set-or-append Sources <| datatable(Id:string, Citation:string)
  ["S1", "Field logger export, unit 12",
   "S2", "Teardown report, p. 4",
   "S3", "Thermal model, run 7"]

.set-or-append Links <| datatable(Src:string, Dst:string, Rel:string)
  ["C1", "C3", "depends-on",
   "C1", "C4", "depends-on",
   "C2", "C5", "depends-on",
   "C2", "C6", "depends-on",
   "C3", "S1", "cites",
   "C4", "S3", "cites",
   "C5", "S2", "cites",
   "C6", "S2", "cites"]
-->

Research produces claims that rest on other claims, measurements and
sources, and it keeps more than one explanation alive until the
evidence decides. A graph holds that structure naturally: claims and
sources are nodes, and "depends on", "cites", "contradicts" and
"supersedes" are edges. gokql stores the nodes and edges as ordinary
append-only tables and queries them as a graph in KQL, GQL or
openCypher, so the same data answers "what supports this?", "what
breaks if this measurement is wrong?" and "which hypothesis has more
independent support?".

This is the [agent memory](../skills/agent-memory.md) pattern at research scale,
and it suits a person and an AI assistant working on the same body of
evidence: the assistant can test variants and record what it finds,
while the history of every claim stays intact.

## The data

Two competing explanations of why a battery pack failed early, the
measurements and observations each depends on, and the sources those
cite:

```kql
Claims
| project Id, Kind, Text
```

```output
Id    Kind         Text
────  ────         ────
C1    hypothesis   The pack failed from overheating
C2    hypothesis   The pack failed from a manufacturing defect
C3    measurement  Peak cell temperature reached 61 C
C4    computation  The thermal model predicts 60.4 C at full load
C5    observation  Separator damage is confined to one cell
C6    observation  The damaged cell is from production lot 7
(6 rows)
```

## The graph

```kql
.create-or-alter function Evidence() {
    let nodes = union (Claims | project Id, Text, Label = Kind), (Sources | project Id, Text = Citation, Label = "source");
    Links | make-graph Src --> Dst with nodes on Id
}
```

## What does each hypothesis rest on?

Everything a hypothesis depends on, down to its sources:

```kql
Evidence()
| graph-match (h)-[e*1..4]->(s)
    where h.Label == "hypothesis" and s.Label == "source"
    project Hypothesis = h.Id, Source = s.Text
| summarize Sources = make_set(Source) by Hypothesis
| order by Hypothesis asc
```

```output
Hypothesis  Sources
──────────  ───────
C1          ["Field logger export, unit 12","Thermal model, run 7"]
C2          ["Teardown report, p. 4"]
(2 rows)
```

`C1` rests on a logger export and a thermal model, two independent
sources; `C2` rests on two observations from one teardown report. The same
question in openCypher:

```kql
#crp query_language=opencypher
#crp query_graph_reference=Evidence
MATCH (h:hypothesis)-[*1..4]->(s:source)
RETURN h.Id AS hypothesis, count(DISTINCT s) AS independent_sources
ORDER BY hypothesis
```

```output
hypothesis  independent_sources
──────────  ───────────────────
C1          2
C2          1
(2 rows)
```

## What breaks if a measurement is wrong?

If the temperature reading in `C3` is revised, every claim upstream of it needs
review:

```kql
Evidence()
| graph-match (affected)-[e*1..4]->(m)
    where m.Id == "C3"
    project Affected = affected.Id, Text = affected.Text, Hops = array_length(e)
```

```output
Affected  Text                              Hops
────────  ────                              ────
C1        The pack failed from overheating  1
(1 rows)
```

## Recording a contest between hypotheses

A contradiction is an edge too. When a new observation counts against
one hypothesis, append it; nothing is overwritten, and the graph now
carries the conflict:

```kql
.set-or-append Claims <| datatable(Id:string, Text:string, Kind:string, Confidence:string)
  ["C7", "Other lot 7 cells in the fleet show no damage", "observation", "tested"]
```

```kql
.set-or-append Links <| datatable(Src:string, Dst:string, Rel:string)
  ["C7", "C2", "contradicts",
   "C7", "S2", "cites"]
```

```kql
Evidence()
| graph-match (o)-[e]->(h)
    where e.Rel == "contradicts"
    project Observation = o.Text, Against = h.Text
```

```output
Observation                                    Against
───────────                                    ───────
Other lot 7 cells in the fleet show no damage  The pack failed from a manufacturing defect
(1 rows)
```

## Working with assumption variants

Keeping hypotheses side by side means asking "if we assume X, what
follows?" without deleting the alternative.
The [exploratory reasoning](../skills/exploratory-reasoning.md) skill takes this further:
alternative definitions are listed as data, every combination becomes
a hypothesis tested by a query, and doubt about an assumption
propagates to everything that rests on it. A variant explored and
abandoned remains visible as history, which is the point: the record
of what was tried is part of the research.

## Practical notes

- Keep `Id`s short and stable; cite them in prose and in edges.
- Give every claim a `Kind` and a `Confidence`, and every
  measurement or observation a `cites` edge to a source.
- Corrections are new rows plus a `supersedes` edge, never edits; see
  [agent memory](../skills/agent-memory.md#a-later-session-corrects).
- For large literatures, chunk and embed the sources
  ([embeddings](../guide/embeddings-and-ai.md)) and link claims to the
  chunks they were extracted from.

## See also

- [Exploratory reasoning](../skills/exploratory-reasoning.md): generating and testing variants from alternative definitions
- [Research register](../skills/research-register.md): claims whose standing is derived from independent tests
- [Graphs](../guide/graphs.md): graph-match, graph models, GQL and openCypher in full
- [Agent memory](../skills/agent-memory.md)
