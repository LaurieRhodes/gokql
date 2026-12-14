<!-- gokql:setup
@file skills/serving-knowledge/setup.kql
-->

# Serving knowledge

A chatbot answering staff questions from company policy, or an
application looking up reference data, needs a body of knowledge that
it can query but not change, that says which version of each answer is
in force, and that cites where each answer comes from. The
serving-knowledge skill sets this up in gokql: articles are versioned
and dated, a small set of stored functions is the contract clients
call, and the database is served read-only over HTTP. The skill itself
is [skills/serving-knowledge](../../skills/serving-knowledge/SKILL.md);
this page explains how it works.

## How it works

- **Articles are versioned and dated.** A change is a new version of
  the article, with the date it takes effect. Drafts and future-dated
  changes can be loaded early; they are served only once published and
  in effect. A withdrawn article stops being served, and its history
  stays.
- **Functions are the contract.** Clients call the functions in the
  `api` folder, which they discover with `.show functions`. The tables
  behind them can be reorganised without breaking a client.
- **Every answer carries a citation**: the article, its version, its
  section and the date it took effect.
- **Two copies of one directory, in effect.** The maintainer writes
  with the CLI; the server opens the same directory read-only and sees
  each change on its next request.

```mermaid
flowchart LR
    M["maintainer<br/>(CLI, writable)"] -- ".set-or-append Articles" --> D[(knowledge base<br/>directory)]
    D --> S["gokql -serve<br/>readonly"]
    S -- "api functions over HTTP" --> C1[chatbot]
    S --> C2[application]
```

## The data model

One table holds every version of every article:

```mermaid
erDiagram
    ARTICLES {
        string Id
        long Version
        string Title
        string Section
        string Text
        string Owner
        datetime Effective
        string Status
        string Source
        string SessionId
    }
```

| Column | Values |
|---|---|
| `Status` | `draft`, `published`, `withdrawn` |
| `Version` | 1, 2, …; the highest version in effect is served |
| `Effective` | when the version takes effect; a future date waits |
| `Owner` | who answers for the article: named when the knowledge base has no answer |
| `Source` | the document and section the text comes from |

For each article, the server picks the highest version that is
published or withdrawn and whose date has passed, and serves it if it
is published:

```mermaid
flowchart TD
    A["all versions of an article"] --> B{"status draft?"}
    B -- yes --> X[ignored]
    B -- no --> C{"Effective in the future?"}
    C -- yes --> X
    C -- no --> D["highest such version"]
    D --> E{"published?"}
    E -- yes --> S[served]
    E -- "withdrawn" --> W["not served; listed by ChangesSince"]
```

## The contract

| Function | Folder | Returns |
|---|---|---|
| `Sections()` | api | sections, with article counts and titles |
| `Search(terms)` | api | current articles with a word beginning with each term, with citations |
| `Article(id)` | api | one article in full, with owner and citation |
| `ChangesSince(since)` | api | articles changed, added or withdrawn since a date, with their owners |
| `Scheduled()` | api | changes published to take effect later |
| `CurrentArticles()` | internal | the version of each article in force |
| `ServingLint()` | internal | problems to fix before publishing |

## A worked session

### Publishing

A staff handbook with travel, leave and IT articles. The travel
article already has a second version, dated 2099, which raises the
late-work threshold; purchased leave is still a draft; the laptop
article has been withdrawn:

```kql
.set-or-append Articles <| datatable(Id:string, Version:long, Title:string, Section:string, Text:string, Owner:string, Effective:datetime, Status:string, Source:string, SessionId:string)
  ["HB-TRAVEL-1", 1, "Taxis after late work", "Travel", "Staff who finish work after 21:00 may take a taxi home and claim it. Keep the receipt and note the project.", "Finance", datetime(2024-01-01), "published", "Travel policy 2024, s. 3", "p1",
   "HB-TRAVEL-1", 2, "Taxis after late work", "Travel", "Staff who finish work after 22:00 may take a taxi home and claim it. Keep the receipt and note the project.", "Finance", datetime(2099-07-01), "published", "Travel policy 2099, s. 3", "p1",
   "HB-LEAVE-1", 1, "Annual leave", "Leave", "Full-time staff accrue 20 days of annual leave a year. Leave of more than 10 consecutive working days needs approval a month ahead.", "People", datetime(2023-07-01), "published", "Leave policy, s. 1", "p1",
   "HB-LEAVE-2", 1, "Purchased leave", "Leave", "Staff may buy up to 10 extra days of leave a year through salary deduction.", "People", datetime(2025-01-01), "draft", "Leave policy draft, s. 4", "p1",
   "HB-IT-1", 1, "Laptop replacement", "IT", "Laptops are replaced every three years. Raise a ticket with the service desk.", "IT", datetime(2023-01-01), "published", "IT standards, s. 2", "p1",
   "HB-IT-1", 2, "Laptop replacement", "IT", "Withdrawn: replacement is now covered by the device lease.", "IT", datetime(2025-03-01), "withdrawn", "IT standards, s. 2", "p1"]
```

```kql
ServingLint()
```

```output
Problem  Id
───────  ────
(0 rows)
```

Of six rows, two articles are served: the draft waits, the 2099
version is not yet in effect, and the laptop article is withdrawn.

```kql
Sections()
```

```output
Section  Articles  Titles
───────  ────────  ──────
Leave    1         ["Annual leave"]
Travel   1         ["Taxis after late work"]
(2 rows)
```

### Answering

A staff member asks whether they can get a taxi home after working
late. The chatbot searches, and answers from the version in force,
citing it:

```kql
Search("taxi")
| project Id, Text, Cite
```

```output
Id           Text                                                                                                         Cite
────         ────                                                                                                         ────
HB-TRAVEL-1  Staff who finish work after 21:00 may take a taxi home and claim it. Keep the receipt and note the project.  HB-TRAVEL-1 v1, Taxis after late work (Travel), in effect from 2024-01-01
(1 rows)
```

Asked about laptop replacement, it finds nothing current, so it says
the handbook no longer covers it; the change is visible to anyone who
asks what has changed:

```kql
Search("laptop")
| count
```

```output
Count
─────
0
(1 rows)
```

```kql
ChangesSince(datetime(2025-01-01))
```

```output
Id       Title               Section  Version  Status     Effective             Owner
────     ─────               ───────  ───────  ──────     ─────────             ─────
HB-IT-1  Laptop replacement  IT       2        withdrawn  2025-03-01T00:00:00Z  IT
(1 rows)
```

Changes already published for a future date can be announced before
they apply:

```kql
Scheduled()
| project Id, Effective, Text
```

```output
Id           Effective             Text
────         ─────────             ────
HB-TRAVEL-1  2099-07-01T00:00:00Z  Staff who finish work after 22:00 may take a taxi home and claim it. Keep the receipt and note the project.
(1 rows)
```

Asked about purchased leave, `Search("purchased leave")` finds nothing:
the article is a draft. The chatbot says the handbook has no answer
and names the owner of the Leave section, from `Article("HB-LEAVE-1")`:

```kql
Article("HB-LEAVE-1")
| project Id, Owner, Cite
```

```output
Id          Owner   Cite
────        ─────   ────
HB-LEAVE-1  People  HB-LEAVE-1 v1, Annual leave (Leave), in effect from 2023-07-01
(1 rows)
```

### Changing an article

A new version is a new row: the same `Id`, the next `Version`, every
column copied and only what changed altered. Publishing purchased leave
from a past date makes it current at once:

```kql
.set-or-append Articles <| datatable(Id:string, Version:long, Title:string, Section:string, Text:string, Owner:string, Effective:datetime, Status:string, Source:string, SessionId:string)
  ["HB-LEAVE-2", 2, "Purchased leave", "Leave", "Staff may buy up to 10 extra days of leave a year through salary deduction.", "People", datetime(2025-01-01), "published", "Leave policy 2025, s. 4", "p2"]
```

```kql
Search("purchased leave")
| project Id, Cite
```

```output
Id          Cite
────        ────
HB-LEAVE-2  HB-LEAVE-2 v2, Purchased leave (Leave), in effect from 2025-01-01
(1 rows)
```

### Serving

The served directory's `gokql.yaml` makes the server read-only:

```yaml
server:
  addr: 127.0.0.1:8080
  name: handbook
  readonly: true
```

```bash
gokql -serve -db /srv/handbook
```

A client discovers the contract:

```bash
curl -s localhost:8080/v1/rest/mgmt -H 'Content-Type: application/json' \
  -d '{"db": "handbook", "csl": ".show functions | where Folder == \"api\" | project Name, Parameters, DocString"}'
```

```text
{"Tables":[{"TableName":"Table_0","Columns":[...],"Rows":[
  ["Sections","()","The sections of the knowledge base and how many articles each holds"],
  ["Search","(terms: string)","Articles whose title or text contains every whole term given (separated by spaces), with citations"],
  ["Article","(id: string)","One article in full, with its owner and citation"],
  ["ChangesSince","(since: datetime)","Articles that changed, were added or were withdrawn since the given date, with the version in effect"]]}]}
```

and calls it:

```bash
curl -s localhost:8080/v1/rest/query -H 'Content-Type: application/json' \
  -d '{"db": "handbook", "csl": "Search(\"taxi\") | project Id, Cite"}'
```

```text
{"Tables":[{"TableName":"Table_0","Columns":[...],"Rows":[
  ["HB-TRAVEL-1","HB-TRAVEL-1 v1, Taxis after late work (Travel), in effect from 2024-01-01"]]}]}
```

Writes are refused, and so are queries that would read files on the
server or fetch from the web:

```text
.set-or-append Articles <| ...
{"error":"the database is open read-only: write commands are refused"}

csv("/etc/hostname")
{"error":"csv: reading local files is disabled for queries served over HTTP: list the folders served queries may read under server.files in gokql.yaml"}

externaldata(x:string)["https://example.com/a.csv"]
{"error":"externaldata: callout to https://example.com/a.csv is not allowed: the callout policy has no external_data rule for it. Add one under callouts in gokql.yaml: {CalloutType: external_data, CalloutUriRegex: <regex>, CanCall: true}"}
```

These replies were captured from a running server; the column lists
are shortened.

## Securing the server

A client of the server can send any query, and a chatbot's queries can
be steered by the people talking to it. The server limits what such
queries reach:

- **Writes** are refused when the server is read-only
  (`server.readonly`).
- **Files on the server** cannot be read: file sources such as `csv()`
  and `externaldata` with a path are refused for served queries unless
  `server.files` lists folders they may read. A knowledge base needs
  none.
- **The web** cannot be reached: `externaldata` over HTTP needs a
  callout rule that allows it, and a knowledge base needs none.

Beyond that:

- Keep the server on `127.0.0.1`, or behind an authenticating proxy
  with TLS: `gokql -serve` has no authentication of its own
  ([security](../guide/security.md#serving)).
- Run it as a user that can read only the knowledge base directory, so
  a mistake in its configuration exposes nothing else.
- Give the chatbot only the `api` functions in its instructions, and
  have its tool layer reject anything else; the server does not
  restrict which functions or tables a client may call.

## Limits

- `Search` matches word beginnings (`claim` finds `claims`), not
  synonyms or other word forms. Combine it with
  [knowledge recall](knowledge-recall.md) embeddings for search by
  meaning; the served functions can use `embed_text` if the server has
  an embedding backend.
- There is no per-client access control: everything served is visible
  to every client. Serve separate databases for separate audiences.
- A read-only chatbot cannot record unanswered questions in the
  database; log them in the chatbot's own layer, and add the answers
  as articles.

## Installing the skill

Copy [skills/serving-knowledge](../../skills/serving-knowledge) into
the skills directory of the agent that maintains the knowledge base,
and of the chatbot that answers from it (for Claude Code,
`~/.claude/skills/`). Create the database with the setup script:

```bash
gokql -db /srv/handbook -discover < skills/serving-knowledge/setup.kql
```

## See also

- [The skill](../../skills/serving-knowledge/SKILL.md) and its [setup script](../../skills/serving-knowledge/setup.kql)
- [Serving over HTTP](../guide/serving.md) and [security](../guide/security.md)
- [Knowledge recall](knowledge-recall.md): a document library with search by meaning
