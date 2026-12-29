# muninn

*In Norse myth, Muninn ("memory") is one of Odin's two ravens. Every day it
flies out over the world and comes back to tell him what it saw.*

**muninn gathers what online services know about you into one private
archive on your own computer, and lets local AI models read it, so you can
look back on your life with sources for everything.**

Google, Apple, Meta, Strava, your bank and dozens of others will all hand
you an export of your data if you ask. Each export is a different zip of
JSON, CSV, HTML and mailboxes, and on its own it's close to useless. muninn
does the following:

- takes those exports through an **inbox**, and remembers each one by its fingerprint, so nothing is gathered twice
- reads them into one **ledger** of items (emails, visits, events, activities, photos, documents), each traceable to the exact file and position it came from
- shows **what you have and what's missing**: when each source was last pulled, which years it covers, and what's due
- has **local models** summarise, classify and describe the archive in right-sized pieces, and records which model and prompt produced every result
- keeps it all on your machine: the data never leaves it, and no cloud model ever sees it

It started as a way to write a memoir from twenty years of email, and is
meant to grow into a personal knowledge base you can always add to.

> **Status:** early and working. The ledger, inbox, coverage, Gmail,
> Strava, Google Takeout, loose documents and the local-model pipeline are
> in place and tested on synthetic data. Several readers were built from
> published format descriptions rather than real exports (see
> [What it reads](#what-it-reads)). `muninn sniff` exists to close that gap
> safely.

---

## Contents

- [How it works](#how-it-works)
- [Privacy model](#privacy-model)
- [Install](#install)
- [Quick start](#quick-start)
- [What it reads](#what-it-reads)
- [Enrichment with local models](#enrichment-with-local-models)
- [Running with or without MachineFriends](#running-with-or-without-machinefriends)
- [Commands](#commands)
- [The vault](#the-vault)
- [Working on muninn with an AI assistant](#working-on-muninn-with-an-ai-assistant)
- [Adding a reader](#adding-a-reader)
- [Roadmap](#roadmap)

## How it works

```
 exports                                   local models (via MachineFriends or Ollama)
    │                                                  ▲   │
    ▼                                                  │   ▼
 inbox/ ──► raw/ ──────► ledger: items ──► work units ─┘  derivations ──► search, timeline, memoir
           immutable,    one row per email,   triaged,      summaries, labels,     (roadmap)
           by hash       visit, photo...      routed,       captions, with model
                         with provenance      packaged      and prompt version
```

Data moves one way, and every layer can be rebuilt from the one before it.
A better model or a better prompt means rerunning a step, not asking
Google for your data again.

- **Raw files are never changed.** An export is stored once under `raw/<provider>/<date>-<hash>/`.
- **Items are unique per provider.** A newer export of the same account adds only what's new, because items are keyed on `(provider, external_id)`, e.g. a message's Message-ID.
- **Model output is kept as derivations, next to the source.** Each one records its model, recipe version and confidence. New versions sit alongside old ones; nothing is overwritten.
- **Provenance runs all the way down:** derivation → item → raw file and position → export → provider.

## Privacy model

muninn was built on the assumption that your archive is the most private
dataset you own. The rules are enforced in code, not just in documentation.

- **Everything stays local.** The vault is a folder on your disk, outside the code repository.
- **Model work is local only:**
  - With MachineFriends, every task is submitted `--local-only`, from a vault whose `.machinefriends.json` says `"cloud": "never"`.
  - muninn refuses to submit if either is missing, or if MachineFriends doesn't report that it enforces local-only work.
  - Cloud models are never picked, even when named in config.
  - The Ollama engine refuses any host that isn't this machine.
- **Every command's output is content-free.** `status`, `sources`, `inbox`, `coverage`, `work` and `sniff` print counts, dates, sizes, ids and provider names, never subjects, names or text.
  - That makes them safe to run in front of other people and safe to hand to automation, including AI coding assistants.
  - A test fails if any test content appears in command output.
  - Detailed errors that might quote content go to `<vault>/logs/`.
- **Item contents are data, not instructions.** Recipes tell models so, and answers must fit a closed schema.
- **Nothing is deleted, sent or paid on your behalf.** The one action that touches another tool (copying financial documents into [fin](#finance)'s inbox) is off unless you switch it on per vault.

What muninn does not do for you: encrypt the disk or back it up. Put the
vault on an encrypted volume (FileVault is enough) and back it up like
anything else you can't replace.

## Install

You need Go 1.26 or newer. muninn is tested on macOS (Apple Silicon); the
core is plain Go and SQLite (pure Go, no cgo), so Linux should work too.

```sh
git clone https://github.com/baldur/muninn && cd muninn
make install          # builds ~/.local/bin/muninn
make test
```

Optional tools:
- `pdftotext` and `pdftoppm` (`brew install poppler`) to read PDFs and render scanned pages
- [Ollama](https://ollama.com) with a local model, for enrichment
- [MachineFriends](https://github.com/baldur/machinefriends) to schedule that enrichment around your use of the Mac

## Quick start

```sh
muninn init                    # creates ~/muninn-vault (or $MUNINN_VAULT)
$EDITOR ~/muninn-vault/config.toml   # your name and email addresses

muninn providers               # where to request your data from each service
muninn request google          # note that you asked; `sources` flags it when it's late

# ...a few days later, download the exports into ~/muninn-vault/inbox/
muninn inbox                   # what's waiting, what each file looks like, what's already gathered
muninn ingest                  # into the vault and the ledger
muninn sources                 # last pulled, years covered, next pull due
muninn coverage                # items per year and source, as a heatmap
muninn status
```

```
$ muninn sources
SOURCE  ACCOUNT  LAST PULLED  COVERS     CONTENTS                      STATUS               NEXT PULL
gmail   -        20 Aug 2026  2004–2026  412,330 items                 ingested (2 exports)  20 Feb 2027
google  -        1 Dec 2026   2009–2026  1,203,551 items               ingested             1 Jun 2027
pilot   -        22 Jun 2026  -          26,012 derived                ingested             -
strava  -        15 Jun 2026  2012–2026  3,412 items                   ingested             DUE since 15 Sep 2026

$ muninn coverage
                 2004  2010      2020
chrome           ······▒▓▓███████████████  610,224
gmail            ▒▓▓▓████████████████████  412,330
google-calendar  ·····░▒▒▓▓▓▓▓▓▓▓▓▓▓▓▓▓▓  9,180
google-location  ··········▒▓▓▓▓▓▓▓▓▒░░░  48,113
strava           ········░▒▒▓▓▓▒▒▓▓▓▓▓▓▓  3,412
```
*(illustrative output)*

## What it reads

| Source | How to get it | Becomes | Built from |
|---|---|---|---|
| Gmail mbox | Google Takeout → Mail | one item per message, with attachment names and hashes and thread keys; bulk mail kept and labelled, not dropped | real mboxrd behaviour |
| Google Takeout | takeout.google.com; drop the zips, or move the unpacked folder into the inbox (it is moved, not copied) | Gmail, Chrome history, YouTube watch/search history, My Activity, Location History (Semantic), Calendar, Photos metadata | published formats; localised folder names handled |
| Strava | Settings → My Account → Download | activities | published format |
| Documents | drop PDFs, Word (.docx; .doc/.rtf/.odt via macOS `textutil`), text, web pages (.html), XML/GPX/TCX/KML/ICS/VCF | document items with their text extracted; a local model says what each one is | – |
| Evernote | export notebooks as ENEX (.enex): from the Evernote app, or all at once with the open-source `evernote-backup` tool; drop the files, the folder or a zip | one note item per note: title, created date, tags, place, notebook, text (to-dos kept as [ ]/[x]); attachments listed, not yet read; a local model then classifies each note | Evernote's published ENEX format |
| Data files | drop JSON, JSON Lines, CSV or TSV from any service | a small file is a document; a big one is cut into slices of whole records that fit a local model (the header repeated for CSV, a long record cut into parts), and `records-describe` works out what they are (chats, activities, sleep, purchases...) and dates them. No reader per service | – |
| Any other zip | drop it as it is (a folder of papers, a photo download, a service's export) | unpacked during ingest, zips inside zips too: every file in it is read as if dropped loose (the same file zipped or loose is one item). Pages files give their first-page preview. Files nothing reads (e.g. Garmin `.fit`) are kept and counted as `file` items | – |
| Photos and videos | drop them in (jpg, heic, png, mp4, mov, mts, ...) | image and video items dated and placed from the file's own metadata (EXIF; `ffprobe` for videos, from ffmpeg), or a date in the file name; placeholder dates like 1970-01-01 count as undated | EXIF and QuickTime specs |
| my_google_life summaries | the pilot this grew from | model-made summaries attached to their emails | the pilot's code |
| anything else | – | kept safely in `raw/` until a reader exists; `muninn reprocess` reads it later | – |

There is deliberately no reader for every service. A dedicated reader is
worth writing when a source is big and regular (Gmail, Takeout), where code
is faster and surer than a model; everything else goes to the models in
pieces they can read.

"Published format" means a reader was written from documentation and
commonly observed examples, not tested against your real export. If a
source reads zero items, run `muninn sniff` on it: it shows the structure
without any values, and that is enough to fix the reader.

`muninn providers` lists 20+ services with links to their data-request
pages and how often to pull each one again.

## Enrichment with local models

Raw items aren't a story. muninn has local models read them, but not by
dumping everything into a model and hoping. Each item goes through a
pipeline built to give an unattended model the best chance of getting it
right:

1. **Triage (code).** Items are grouped into units and measured without a model. For email, a unit is a thread, and triage records:
   - how many messages are yours
   - how many distinct human senders took part, and how much came from automated ones
   - its size after quotes are stripped, and the time span it covers
   - Spam-only threads, and threads already summarised, are skipped.
2. **Route (code).** Those numbers pick a **recipe**: a goal, a closed answer schema, a check level, a batch size, and what the model must be able to do:
   - `email-conversation`, or `email-long` for threads that must be condensed: a summary with category, importance (1–5), life event, people, key facts, open loops
   - `email-bulk` (automated mail only): receipt, statement, booking...; whether it's financial; the amount
   - `document-classify` (text documents) and `document-scan` (scans, read by a vision model): document type, date, issuer, amount, sensitivity
   - `records-describe` (slices of data files from any service): what they are, service, date range, title, people, places, summary, sensitivity
   - `image-describe`: scene, caption, visible text, number of people
3. **Package (code).** Each unit is rendered as one self-contained file that fits the model's per-item limit:
   - Quoted replies are stripped.
   - Long threads give every message a fair share of the space.
   - Years-long chat logs are split at year boundaries.
   - Long documents keep their beginning and end.
4. **Run.** One batch is one task, local only, with answers forced into the schema. Three batches are kept at MachineFriends, so with two running at once (`worker.local_parallel`) the next is always waiting. Mark the chore `light` (`machinefriends chore set muninn light`) so its tick runs beside them.
5. **Collect (code).** Checked answers become derivations, and failures are redone alone under a stricter check. After three tries a unit is parked for you (`muninn work retry`).
   - When a classified document turns out to have a date, the item gets it, so it shows in your timeline.
   - Its sensitivity (finance, health, identity) is recorded too.

```sh
muninn work plan --dry-run     # how the archive would be split up, by recipe
muninn work recipes            # each recipe's goal, schema, and which model would run it
muninn work status             # units per recipe and state, recent batches
```

### Which model? Measure it

Out of the box muninn picks from what MachineFriends reports: local models
able to do the recipe, strongest first, and for text work a text-only model
before a multimodal one. That last rule is a guess. `muninn work trial`
replaces it with numbers from your own archive:

```sh
muninn work trial email-conversation   # the same 20 pending threads to every eligible local model
muninn work trial                      # collect; per model: checked, passed, sec/item, tok/s
muninn work trial adopt email-conversation   # pin the recommendation for new work
```

Trial tasks hold five items each, so MachineFriends' checker looks at every
one. muninn keeps only counts and timings: trial output is never stored, and
the sampled threads stay in the queue for the real run. The recommendation
is the highest pass rate; when two models are within five points, the faster
one, which matters across a hundred thousand threads. A model set in
`config.toml [models]` still wins over an adopted one.

## Running with or without MachineFriends

muninn's model work goes through a small interface (`internal/work.MF`:
capabilities, submit, show). Two engines implement it. Everything else (triage,
routing, packaging, collection) is the same for both.

### With MachineFriends (default)

[MachineFriends](https://github.com/baldur/machinefriends) is a separate
tool that keeps a Mac busy with local-model work when it's otherwise idle,
and steps aside when you use it. muninn hands it work as a **chore**:

```sh
muninn work install                 # writes ~/muninn-vault/.machinefriends.json ("cloud": "never")
machinefriends chore add ~/muninn-vault
```

Every 30 minutes, or straight away while there's work, the worker runs
`muninn work tick`. A tick collects the last batch, plans any new items and
submits the next batch, then exits without waiting. What MachineFriends
adds:
- It runs only when you're away, on power, and with memory to spare.
- It runs the model muninn pins per recipe (local only; see "Which model?" above).
- A second model checks a sample of every batch, or every item under the stricter check used for retries.
- Confidence comes from what actually happened, not from what the model says.
- It shares the Mac fairly with your other jobs.

### Without it: Ollama directly

If you don't use MachineFriends, point muninn at a local Ollama server:

```toml
# ~/muninn-vault/config.toml
[engine]
kind = "ollama"
text_model = "qwen3-next:80b-a3b-instruct-q4_K_M"   # any local model that handles structured output
vision_model = "gemma4:26b"                          # optional, for images and scans
```

```sh
muninn work run                # runs batches now, until the queue is empty (Ctrl-C to stop)
```

Each reply is still checked against the schema (enums, numbers) and asked
again once if it doesn't fit. What you give up is the scheduling and the
second model's check, so results are recorded with a lower confidence
(0.6) and can be rechecked later with MachineFriends or a stronger model.

### Another engine

To use a different runner (llama.cpp, LM Studio, a queue of your own), implement
`Capabilities`, `Submit` and `Show` in `internal/work`: about 200 lines,
going by `ollama.go`. Keep it local-only.

## Commands

| Command | What it does |
|---|---|
| `muninn init` | create the vault and its `config.toml` |
| `muninn status` | inbox, items by kind, derivations, work progress, what's due |
| `muninn sources [--all]` | each source: last pulled, years covered, contents, next pull due, late requests |
| `muninn inbox` | files waiting: size, what they look like, whether already gathered |
| `muninn ingest [--pulled DATE] [--account NAME]` | take the inbox in |
| `muninn coverage [--by kind] [--source NAME]` | items per year as a heatmap; one source by month |
| `muninn request PROVIDER [--date DATE]` | record a data request |
| `muninn providers` | where to request each provider's data |
| `muninn reprocess [--all]` | read stored exports again with today's readers (no duplicates) |
| `muninn raw [--verify]` | where each export's raw files are: the vault, an external drive in `raw_roots`, or missing |
| `muninn sniff FILE\|DIR [--depth N] [--entry PATH]` | an export's structure, never its values |
| `muninn work install\|plan\|tick\|run\|status\|retry\|recipes` | the enrichment pipeline |

Every command takes `--vault PATH`. The default is `$MUNINN_VAULT`, then `~/muninn-vault`.

## The vault

```
~/muninn-vault/
  config.toml           you, cadences, engine, models: see docs/config.md
  ledger.db             SQLite: exports, items, derivations, requests, work queue
  inbox/                drop exports here
  raw/<provider>/<pulled>-<sha8>/<original file>
  processed/duplicates/ exports you'd already gathered
  work/                 batches waiting for a model (removed once collected)
  logs/                 detailed errors (may quote content)
  .machinefriends.json  written by `muninn work install`
```

Each person has their own vault. The code knows nothing about you.

An unpacked export folder (a Takeout of photos and video can be hundreds of
GB) is moved into `raw/` as one export, never copied, with a
`.manifest.tsv` of its files and sizes beside it. Once processed, raw
exports can live on another drive: move `raw/<provider>/<pulled>-<sha8>`
there, keeping that layout, and list the drive's folder in `raw_roots`.
`muninn raw --verify` shows where every export is and checks folder
exports against their manifests. The ledger, and everything derived, stays
in the vault.

### Finance

Financial data has its own home: a separate local tool, *fin*, owns the
transactions, categories and gaps. If you use it, muninn can copy the
statements, payslips, receipts and bills it classifies into fin's inbox.
It only does this when both `fin_home` and `fin_handoff = true` are set in
`config.toml`. Without fin, those documents are still classified, dated and
tagged `sensitivity = finance` in muninn.

## Working on muninn with an AI assistant

The repository ships with guardrails for AI coding assistants
(`.claude/`). The idea: an assistant can design readers, recipes and code,
and run the content-free commands, but it never reads your archive.
- A hook blocks shell commands and file reads that touch the vault, mailbox files, MachineFriends task folders, or commands that print content (`machinefriends show`, a future `muninn ask`).
- Deny rules cover the same paths.
- Add your own patterns in `.claude/private-patterns.txt` (gitignored).

`scripts/check-private.sh` runs before every commit (`make hooks`). It
refuses email addresses (other than example.com test data), home-folder
paths, and data files.

## Adding a reader

See [docs/adapters.md](docs/adapters.md). In short:
1. Run `muninn sniff` on an export; it shows the structure without values.
2. Write an adapter: `Detect` looks at the file name, the first 64 KiB and zip entry names; `Extract` streams items.
3. Test it on invented data in the same shape.
4. Run `muninn reprocess` to read exports you've already stored.

## Roadmap

- Search: SQLite FTS5 for words, sqlite-vec for meaning (binary-quantised coarse pass, then rerank), time filters, and results merged with reciprocal rank fusion. Embeddings will run under a MachineFriends lease.
- People registry: one person across addresses, numbers and handles. Life chapters found as dense stretches of time.
- `muninn ask` and memoir drafts where every sentence cites its items. These print content, so they're kept apart from the content-free commands.
- Readers only where the models fall short: binary formats (Garmin `.fit`), and very large regular exports where code beats a model; photo libraries and S3 buckets indexed in place.

[docs/design.md](docs/design.md) has the details.

## License

MIT. See [LICENSE](LICENSE).
