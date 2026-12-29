# muninn design

## Principles

1. **Local only, and private from cloud AI too.** Local models (Ollama) read
   archive content. Cloud assistants may help write the code, but they never
   see the data. The CLI's content-free output is what makes that practical.
2. **One-way layers, each rebuildable from the one before:**
   inbox → raw (immutable, by hash) → items → derivations → indexes.
   A better model or prompt means rerunning a step, not gathering again.
3. **Provenance everywhere:** answer → derivation → item → raw file + locator → export → provider.
4. **Always extendable:** new sources are new adapters, and new exports are new drops in the inbox.
5. **Generic code, personal vaults:** anyone can run it on their own data.

## Vault

```
~/muninn-vault/
  config.toml      owner name and emails, cadence overrides, fin_home
  ledger.db        SQLite: exports, items, derivations, requests, pointers
  inbox/           drop zone
  raw/<provider>/<pulled>-<sha8>/<original file>
  processed/duplicates/
  logs/            detailed errors (may quote content)
```

## Sources

- **Drop-ins:** exports copied in through the inbox (Takeout, Strava, Facebook, mbox).
- **Pointers** (planned): big live collections indexed in place. Photo vaults, `s3://` prefixes and Photos libraries are registered once and rescanned for changes by hash.
- **Requests:** `muninn request <provider>` records that you've asked. `sources` shows it as awaiting and flags it as late after 30 days. Each provider has a pull cadence (catalog default, overridable in `config.toml`).

## Roadmap

Done:
- Ledger, inbox, ingest, sources, coverage, status, requests
- Readers: Gmail mbox, Strava, Google Takeout (Gmail, Chrome, YouTube/My Activity, Semantic Location History, Calendar, Photos metadata), documents (PDF/docx/text/images), pilot summaries
- `muninn sniff` and `muninn reprocess`
- The work pipeline (below), with email, document, scan and image recipes
- fin handoff (opt-in per vault)
- Engines: MachineFriends, or Ollama directly

Next:
1. Index:
   - SQLite FTS5 (BM25) for words.
   - sqlite-vec for meaning: int8 and binary vectors, coarse search on the 1-bit copy, then rerank on the full vectors.
   - Time-range filters.
   - A people/place/event graph in plain tables.
   - Results merged with reciprocal rank fusion.
   - Embeddings run under `machinefriends lease`.
2. People registry: one person across addresses, numbers and handles, from items' `people` and owner config. Life chapters are found as dense clusters in time.
3. `ask` and the memoir: chapter drafts where every claim cites its items. These commands print content, so they're kept apart from the content-free ones and denied to agents.
4. More readers: Facebook/Instagram, Apple, WhatsApp, Spotify, Amazon, LinkedIn, Garmin; Takeout Contacts and Records.json.
5. Pointer sources: photo vaults and S3 prefixes indexed in place. These could reuse descriptions an existing MachineFriends photo chore already produced.
6. `activity-week` and `photo-day` recipes: weekly and daily digests for the timeline.

## The work pipeline (`muninn work`)

How archive items become work that local models can finish on their own:

```
items ─► triage ─► route ─► package ─► MachineFriends data task ─► collect ─► derivations
          (code)    (code)    (code)       (local only)              (code)
```

1. **Triage** groups items into units and measures each one without a model.
   For email, a unit is a thread. Triage measures:
   - messages from you, as defined by `owner_emails` in `config.toml`
   - distinct human senders, and messages from automated senders
   - size after quote stripping, and time span
   - Spam- and Trash-only threads, and threads already summarized (e.g. by the pilot), are skipped.
2. **Route** picks a recipe from those numbers:
   - `email-conversation`: you or another human took part, and it fits one item.
   - `email-long`: the same, but it has to be condensed.
   - `email-bulk`: only automated senders. It gets a short classification (receipt, statement, booking..., finance yes/no, amount) rather than a summary.
   - Threads you took part in rank first.
3. **Package** renders each unit as one self-contained text file under MachineFriends' per-item limit (`max_item_chars`, read from `capabilities`):
   - Quoted replies are stripped.
   - Long threads are condensed by giving every message a fair share, so short messages stay whole and long ones become marked excerpts.
   - Very long threads (years of chat) are cut at year boundaries and packed into parts of about two budgets each. Unit keys are `thread:<key>#<year>`.
4. **Run**: one MachineFriends data task per batch:
   - `--local-only` on a vault whose `.machinefriends.json` says `"cloud": "never"`. Without both, muninn refuses to submit.
   - A closed JSON `--schema` (enums and numbers are checked mechanically).
   - The executing model is pinned with `--model`. It's chosen from `capabilities`: local only, able to do the recipe (text or vision), strong enough. A model adopted from `muninn work trial` (same sample to every eligible model, scored by MachineFriends' checker and timed) takes precedence, and `config.toml [models]` over both.
   - Batches are sized to stay well within the 60-minute task limit.
5. **Collect**:
   - Items checked `ok`, or not sampled in an accepted batch, become derivations, recorded with the model, the recipe version and the MachineFriends task id.
   - Failed items return alone with `--rigor thorough` (a second model checks every item).
   - After 3 attempts an item is parked for you (`muninn work retry`).
   - The checker's reasons are not stored, since they can quote content.

`muninn work install` makes the vault a MachineFriends chore (`muninn work tick` every 30 minutes, chaining while there's work). Each tick collects a finished batch, plans any new items, and submits the next batch. It never waits.

Recipes to add as readers arrive:
- `document-classify` (text; extracted PDF/scan text): doc_type enum, date, parties, amounts, finance yes/no. Finance documents are handed to fin.
- `records-describe` (text; a slice of a JSON/CSV data file of under 6,000 characters, whole records): what the records are, service, date and date_end (written back to the item when it had none), title, people, places, summary. Generic on purpose: unknown exports need no reader, only slicing (`internal/adapters/records.go`). Zips no reader claims are unpacked by `archive.go`; items inside keep a `zip:path[!/inner]` locator that `adapters.Materialize` opens again for rendering and the fin handoff.

Queue order: documents (24–25) first, then data-file slices (22), then email conversations (20), long emails (15), images (5) and bulk mail (0). Data slices go ahead of the email backlog so every source is read early and the timeline fills in across a life rather than one mailbox first. A unit's priority is its recipe's priority × 100 plus a score under 100, so recipes never overlap: the score (for email, more messages and the user taking part) only orders units of one recipe. `work plan` moves queued units when the scheme or a recipe's priority changes.

Keeping the Mac busy: each tick collects every finished batch and tops up to three at MachineFriends (`InFlight`; two run at once with `worker.local_parallel` 2, the third waits), and asks to run again when the oldest ends. Work left is reported in attempts, not units: a rejected batch uses up an attempt of each of its units, so it counts as progress and MachineFriends doesn't back the chore off after a run of rejections.
- `photo-day` (vision, fast model): the day's photos as a whole-input task, giving scene, caption, place hints and an event label.
- Photo descriptions could reuse what an existing MachineFriends photo chore (e.g. an S3 vault chore) already produced.
- `activity-week` (text over structured data): a weekly digest of Strava/location data for the timeline.

## Bringing in the my_google_life pilot

1. Copy the original mbox into the inbox. The Gmail adapter keeps every message, including the bulk mail and receipts the pilot dropped. Those become tags, not deletions.
2. Copy `out/summaries.jsonl` into the inbox. Its 26k summaries become derivations (`pilot-v1`) and attach to their emails through the pilot's own thread keys, which the adapter rebuilds:
   - `thread_key` = the clean key: first References, else In-Reply-To, else Message-ID, plus "gchat:<partner>" for Google Chat logs.
   - `alt_key` = the first-pass key, which also falls back to the subject.
3. Later, re-summarize selectively with newer local models. New versions sit next to the old ones.
