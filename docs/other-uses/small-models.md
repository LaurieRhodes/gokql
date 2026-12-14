# Small models on a fixed schema

An agent that works through gokql needs to know the schema it is
working in: which tables hold what, how a record is updated, which
functions give the current state. Large models can pick that up from
a skill's text. Small models that run on ordinary hardware mostly
cannot, but a small amount of fine-tuning on one fixed schema makes
them reliable at it. If you adopt a schema with gokql, as the
[skills](../skills/README.md) do, a 4-billion-parameter model running
on a laptop CPU can do the work.

## What was found

Qwen3.5-4B was given the agent-memory, research-register and
serving-knowledge skills and asked to carry out their procedures on
scenarios it had never seen, scored by checking the database
afterwards.

- **Untrained, it could create records but not maintain them.** It
  got 10 of 33 tasks right, and 1 of 18 that changed an existing
  record: it skipped reading the current state and guessed values.
- **After fine-tuning on about 500 examples of those procedures, it
  got all of them right** (33 of 33, and 48 of 48 on a harder set).
  The fine-tune took about 12 minutes on one rented GPU, at about a
  dollar.
- **The gain holds on real data in the same schema.** Real records
  from another project, converted into the trained schema (thousands
  of messy rows), went from 4 of 18 tasks untrained to 13 of 18.
- **It does not carry over to schemas the model has not been trained
  on.** On real databases in their own schemas, the fine-tuned model
  did no better than the untrained one.

So the investment is in the schema. A model trained for one schema
is a component of that system and is not a general gokql agent.

## What that means for a system built on gokql

- **Fix the schema first.** Tables, the functions that give current
  state, and the write procedures should be settled before training.
  The skills are designed this way, and their `setup.kql` scripts are
  the schema.
- **Bring data into the schema.** Content from elsewhere is better
  converted into the trained schema than handed to the model as it
  is.
- **Cover every kind of request you expect.** Asked a type of
  question absent from training, the model invented a function that
  does not exist.
- **Expect to retrain when the schema changes.** A fine-tune at this
  scale is cheap, so this is a routine step.

## Running it on ordinary hardware

- **No GPU is needed.** With 6-bit quantisation (3.5 GB) the model
  kept its full score and completed a task in 37–72 seconds on a
  laptop CPU, or 23–26 seconds with the instructions preloaded (see
  below). A 4-bit build (2.7 GB) is smaller but lost the hardest
  procedures.
- **Give the model the least access it needs.** Asked a read-only
  question, the model once copied a maintenance step from a skill's
  text and tried to drop a table; read-only mode refused it. Open
  databases read-only wherever the model only reads (`gokql -readonly`,
  or the `readonly` setting in `gokql-mcp`), and keep destructive
  maintenance steps out of a small model's prompt.

## Preloading the instructions with llama.cpp

Every conversation opens with the same text: the skill, the tool
definition and any standing instructions. On a CPU, reading that
opening is most of the first turn's cost, and it is identical every
time, so it can be processed once, saved, and loaded at the start of
each conversation. With llama.cpp's `llama-server` this was measured
on a laptop CPU with the 6-bit model, answering questions against
the serving-knowledge skill (an opening of 1,745 tokens):

| | Cold | Opening preloaded |
|---|---|---|
| First turn, reading the prompt | 12–23 s | 0.6–0.7 s (only the question's 32–35 tokens) |
| Whole conversation (several tool calls and an answer) | 36–50 s | 23–26 s |

The saved opening was a 214 MB file. Restoring it took about 0.06
seconds, also into a freshly restarted server, so it can be loaded at
startup. Every answer still passed its checks.

The steps:

1. Start the server with a directory for saved state:

   ```sh
   llama-server -m model.gguf -ngl 0 -c 16384 --jinja \
     -ctxcp 32 -cms 256 --slot-save-path ./slots
   ```

2. Render the opening with the model's chat template. The template
   needs a user turn, so render one and cut the text where it starts:

   ```sh
   curl -s localhost:8080/apply-template -d '{"messages": [
     {"role": "system", "content": "<the skill text>"},
     {"role": "user", "content": "x"}], "tools": [<the tool definition>]}'
   ```

   Keep the returned `prompt` up to the last `<|im_start|>user`.

3. Process it without generating anything, and save it:

   ```sh
   curl -s localhost:8080/completion -d '{"prompt": "<the opening>",
     "n_predict": 0, "id_slot": 0, "cache_prompt": true}'
   curl -s 'localhost:8080/slots/0?action=save' -d '{"filename": "opening.bin"}'
   ```

4. Before each conversation, restore it, then chat as usual on that
   slot (`"id_slot": 0`):

   ```sh
   curl -s 'localhost:8080/slots/0?action=restore' -d '{"filename": "opening.bin"}'
   ```

Keep the opening byte-for-byte the same in every conversation: put
anything that varies (the date, the user's name) after it, or the
saved state no longer matches. Rebuild the file whenever the skill
text changes. Each simultaneous conversation needs its own slot, at
about 200 MB each.

Ollama could not do this for this model. It reuses its cache only
when a whole conversation repeats: a new question reprocessed almost
the entire opening (about 9.5 seconds against 12 cold). Qwen3.5 mixes
attention layers with recurrent ones, which can only resume from a
saved point, and Ollama keeps none at the end of the opening.
`llama-server`'s `-ctxcp` and `-cms` options make it keep such points
as it goes, which alone reused about 1,200 of the 1,745 tokens; the
saved file reuses all of them.
