# Embeddings, semantic search and AI calls

gokql can turn text into embedding vectors, store them in tables, and
rank rows by similarity, so semantic search joins and filters like any
other query. It can also call language models row by row. Each call
outside the process goes either to the embedding backend you configure
or to an endpoint the [callout policy](security.md) allows.

| Surface | Standard KQL? | What it does |
|---|---|---|
| `series_cosine_similarity(a, b[, magnitude_a[, magnitude_b]])`, `series_dot_product(a, b)` | Yes | Compare two vectors |
| `.alter column T.C policy encoding type='Vector16'` | Yes | Store a vector column in 16 bits |
| `evaluate ai_embeddings(Text, ConnectionString)` | Yes | Embed a column through an endpoint, or gokql's embedder |
| `evaluate ai_chat_completion(Messages, ConnectionString)` / `ai_chat_completion_prompt(Prompt, ...)` | Yes | Ask a chat model, once per row |
| `embed_text("...")` | gokql | Embed one string with gokql's embedder |
| `.embed-into T <\| query` | gokql | Embed a query's `Text` column in bulk into table `T`, resumably |
| `.chunk-file "path" into T` | gokql | Split a document into paragraph chunks with headings and line numbers |

## Choosing an embedding backend

gokql's embedder is configured with `GOKQL_EMBED` (or by a host program
through `Engine.SetEmbedder`). Unset, it uses Ollama on
`localhost:11434`.

| `GOKQL_EMBED` | Backend |
|---|---|
| unset or `ollama` | Ollama, `localhost:11434`, the default model |
| `ollama:mxbai-embed-large` | Ollama, a named model |
| `openai` | OpenAI-compatible endpoint, `http://localhost:8080/v1/embeddings` |
| `openai:bge-m3@http://host:8080/v1/embeddings` | A named model and endpoint |
| `mock` / `mock:384` | Deterministic vectors, no network (tests) |

An API key comes from `GOKQL_EMBED_API_KEY` and is never accepted in
the spec, because specs appear in logs and process listings.
`gokql -embed-check` probes the backend; `gokql -embed-setup` writes
(but does not run) a setup script for a local
[llama-server](https://github.com/ggml-org/llama.cpp).

With llama-server, set `--pooling` explicitly (`mean` for most
embedding models) and `-c` to the model's context length. A wrong
pooling mode returns vectors of the right shape and the wrong meaning,
which nothing downstream can detect; `--ubatch-size` must be at least
your largest chunk in tokens.

## Building a searchable corpus

```kql no-run
.chunk-file "./notes/design-notes.md" into Chunks
```

```kql no-run
.embed-into ChunkEmbeddings <| Chunks | project Id, Text, Provenance
```

`.chunk-file` writes one row per paragraph with `Id`
(`<file stem>:c<NNN>`, or `with (idprefix="key")`), `Text`,
`HeadingTrail`, `StartLine`, `EndLine` and `Provenance`. `.embed-into`
embeds the `Text` column and writes `Id`, `Embedding`, `Model` and the
other columns given. It commits in chunks of 500 rows, so an
interrupted run keeps its progress, and re-running the same command
skips Ids already embedded.

Its guards are deliberate:

- **One model per table.** Vectors from two models of the same width
  compare without error and rank nonsense, so the table records the
  model that produced each vector and refuses vectors from another.
  Choose a model with `with (model="nomic-embed-text")`.
- **Unique Ids.** The source must not repeat an `Id`; results are
  joined back on it and resumption skips by it.

## Searching

```kql no-run
let q = embed_text("which latency targets were agreed?");
ChunkEmbeddings
| extend Score = series_cosine_similarity(Embedding, q)
| top 5 by Score desc
| join kind=inner (Chunks) on Id
| project Score, HeadingTrail, Text
```

Filter before ranking (by project, date, source) to search a subset.
`embed_text` is evaluated once per statement for a constant argument,
not once per row. Measure a similarity threshold for your model and
corpus before relying on one: scores are relative.

## Search speed and storage

A similarity search reads and decodes every stored vector, so its
time grows with the number of vectors and their size. On a laptop
(24 cores), ranking 171,000 768-dimension vectors took about 0.2
seconds. These keep it fast:

- **Keep `extend Score = series_cosine_similarity(...)` directly
  before `top`.** That shape is scored chunk by chunk without building
  a row per vector. A `project` or `join` between the two loses it:
  take the top rows first and join afterwards, as above.
- **Store vectors in 16 bits.** `.alter column ChunkEmbeddings.Embedding
  policy encoding type='Vector16'` makes new data written into the
  column store numeric arrays as bfloat16, as ADX's Vector16 does:
  half the bytes of the default 32-bit form, about three significant
  digits per element, which ranking does not notice. A vector is
  derived from its text, so the exact value can be produced again by
  embedding the text with the same model.
  One difference from ADX: ADX re-encodes stored data as it merges
  extents, while gokql's maintenance (`.compact`, `.merge`,
  `.delete records`) copies every row exactly as stored. Rows written
  before the policy keep their form until
  `.compact table ChunkEmbeddings with (vectors=vector16)` converts
  them, which is lossy and cannot be undone. `type='Null'` returns the
  column to the default for later writes.
- **Pass the magnitudes when you know them.** If the vectors are
  normalised to length 1, `series_cosine_similarity(Embedding, q, 1, 1)`
  skips computing them.
- **Use a smaller model for large corpora on CPU.** Embedding the
  corpus is the slow part without a GPU, and a small retrieval model
  (about 33M parameters, 384 dimensions) embeds several times faster
  than a 137M one with little loss in ranking. Questions are short, so
  embedding one costs milliseconds either way.
- **Use the model's prefixes.** Many retrieval models expect one
  prefix on documents and another on questions (`search_document:` and
  `search_query:` for nomic-embed-text, `passage:` and `query:` for
  E5) and rank worse without them.

`gokql -db DIR -embed-eval cases.json` measures retrieval quality
(recall@K and MRR) against a set of hand-written queries whose
relevant text is given as substrings, and exits non-zero below
`-embed-eval-min`, so a model or chunking change can be gated in CI.

## ai_embeddings

The ADX plugin embeds a column through an OpenAI-compatible endpoint,
or through gokql's embedder when the connection string is empty:

```kql no-run
Chunks
| take 100
| evaluate ai_embeddings(Text, "https://myai.openai.azure.com/openai/deployments/text-embedding-3-small/embeddings?api-version=2024-06-01;managed_identity=system")
```

The result adds `Text_embeddings` (and `Text_embeddings_error` with
`IncludeErrorMessages`). The `;...` authentication part is accepted
and ignored; the key comes from `GOKQL_AI_API_KEY` (sent as `api-key`
to `*.azure.com`, as a bearer token elsewhere). The endpoint must be
allowed by an `azure_openai` callout rule. Options:
`RecordsPerRequest` (batching), `ModelParameters` and
`ReturnSuccessfulOnly`.

## ai_chat_completion

```kql no-run
Findings
| take 20
| extend Prompt = strcat("Classify this claim as measurement, inference or speculation. Answer with one word.\n\n", Claim)
| evaluate ai_chat_completion_prompt(Prompt, "http://localhost:11434/v1/chat/completions", dynamic({"ModelParameters": {"model": "llama3.1", "temperature": 0}}))
| project Id, Claim, Kind = Prompt_completion
```

`ai_chat_completion` takes a `dynamic` array of `{role, content}`
messages per row; `ai_chat_completion_prompt` takes a string. Any
OpenAI-compatible chat endpoint works: Azure OpenAI, OpenAI, Ollama's
`/v1`, llama-server, LM Studio. Each row is one request, so filter and
`take` first. A failed call leaves the value null (with
`IncludeErrorMessages`, the error is in `<column>_completion_error`).

## See also

- [Security](security.md): the callout policy and API keys
- [Knowledge recall](../skills/knowledge-recall.md): a skill for answering from versioned documents with citations
- [Agent memory](../skills/agent-memory.md): semantic recall over findings
- [Plugins reference](../reference/plugins.md)
