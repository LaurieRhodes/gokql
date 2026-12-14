# A local cluster of specialised databases

<!-- gokql:setup
@primary project

@db catalogue
.set-or-append Products <| datatable(Name:string, Category:string, Price:real)["Kettle", "Kitchen", 49.0, "Toaster", "Kitchen", 39.5, "Desk lamp", "Lighting", 25.0, "Fan", "Cooling", 59.0]

@db corpus
.set-or-append Mentions <| datatable(Ticket:string, Line:long, Product:string)["T-1041", 12, "Kettle", "T-1041", 14, "Toaster", "T-1077", 3, "Kettle", "T-1102", 7, "Desk lamp"]

.set-or-append Questions <| datatable(Id:string, Question:string, Status:string)["Q1", "Which products do support tickets mention most?", "open"]
-->

Some data belongs in separate databases: a reference catalogue that
rarely changes, a corpus that grows by import, the working notes of a
project, a log source per system. Separate directories keep each one's
ownership, backups and access clear, and let different processes
write to different databases without touching each other. Analysis
still needs them together.

gokql answers as a cluster of such databases. The database you open
lists the others in its [`gokql.yaml`](../reference/configuration.md),
and queries reach them with ADX's own syntax, `database("name")` and
`cluster("name").database("name")`, which LLMs and Kusto users
already know.

## Layout

```
/data/scopes/
  catalogue/      reference data: Products
  corpus/         imported tickets: Mentions
  project/        working notes: Questions   <- opened by the analyst
    gokql.yaml
```

```yaml
# /data/scopes/project/gokql.yaml
cluster: research
databases:
  - name: catalogue
    path: /data/scopes/catalogue
  - name: corpus
    path: /data/scopes/corpus
```

## Querying across

```kql
.show databases
| project DatabaseName, DatabaseAccessMode
```

```output
DatabaseName  DatabaseAccessMode
────────────  ──────────────────
project       ReadWrite
catalogue     ReadOnly
corpus        ReadOnly
(3 rows)
```

```kql
database("corpus").Mentions
| summarize Mentions = count(), Tickets = make_set(Ticket) by Product
| join kind=inner (database("catalogue").Products) on $left.Product == $right.Name
| project Product, Category, Price, Mentions, Tickets
| order by Mentions desc, Product asc
```

```output
Product    Category  Price  Mentions  Tickets
───────    ────────  ─────  ────────  ───────
Kettle     Kitchen   49     2         ["T-1041","T-1077"]
Desk lamp  Lighting  25     1         ["T-1102"]
Toaster    Kitchen   39.5   1         ["T-1041"]
(3 rows)
```

The other databases are read-only from here; the project database
stays writable, so results can be saved next to the question they
answer:

```kql
.set-or-append Answers <| database("corpus").Mentions
| summarize Mentions = count() by Product
| extend QuestionId = "Q1"
```

```kql
Answers
| order by Mentions desc, Product asc
| project QuestionId, Product, Mentions
```

```output
QuestionId  Product    Mentions
──────────  ───────    ────────
Q1          Kettle     2
Q1          Desk lamp  1
Q1          Toaster    1
(3 rows)
```

## Growing it

- **Another cluster**: list a second group of databases under
  `clusters` and reach it with `cluster("archive").database(...)`.
- **Several writers**: each importer writes its own database; the
  analyst's database reads them all.
- **One endpoint**: `gokql -serve` can serve several databases at once
  (`server.databases`), each read-only or writable, for clients such
  as a chatbot ([serving](../guide/serving.md)).
- **One query per database**: `macro-expand` runs a subquery against
  each database of a group and unions the results
  ([the local cluster](../guide/cluster.md#aliases-and-macro-expand)).

## See also

- [The local cluster guide](../guide/cluster.md): every feature, with examples
- [Configuration](../reference/configuration.md)
