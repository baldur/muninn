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

1. ~~Ledger, inbox, ingest, sources, coverage, status~~ (done)
2. ~~Gmail mbox, Strava, pilot summaries~~ (done)
2b. ~~Work pipeline: triage, routing, packaging, MachineFriends batches, collection~~ (done, email recipes; see below)
3. `muninn sniff FILE`: field names, types and counts only, for building adapters for unknown formats without showing content.
4. Google Takeout reader: Location History, Photos sidecars, YouTube, Chrome, Calendar, Contacts, and the Mail mbox inside it.
5. Document pipeline for anything else:
   - Get the text with pdftotext, docx parsing, or OCR (macOS Vision or a vision model).
   - A local model labels it from a fixed vocabulary (letter, contract, receipt, statement, payslip, medical, school, travel, id, manual, other) and pulls out the date, parties and amounts.
   - Low-confidence documents go to a review queue for the person.
6. fin integration:
   - Statements, receipts and payslips are copied into fin's inbox (`fin_home/inbox`). fin stays the owner of transactions.
   - muninn reads transactions into the timeline through fin's CLI, tagged `sensitivity=finance`.
7. Enrichment as MachineFriends chores (`"cloud": "never"`):
   - Thread summaries (re-summarize high-importance threads with newer models), photo captions and scene labels, and video keyframe captions.
   - Embeddings and Whisper transcription run under `machinefriends lease`.
8. Index:
   - SQLite FTS5 (BM25) for keywords.
   - sqlite-vec for meaning: int8 and binary-quantized vectors, coarse search on the 1-bit copy, then rerank on the full vectors.
   - Time-range filters.
   - A people/place/event graph in plain tables.
   - Results merged with reciprocal rank fusion.
9. People registry: one person across email addresses, phone numbers and social handles. Life chapters are found as dense clusters in time.
10. `ask` and the memoir: chapter drafts where every claim cites its items. These commands print content, so they're kept apart from the content-free commands and denied to agents.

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
   - The executing model is pinned with `--model`. It's chosen from `capabilities`: local only, able to do the recipe (text or vision), strong enough. Overridable per recipe in `config.toml [models]`.
   - Batches are sized to stay well within the 60-minute task limit.
5. **Collect**:
   - Items checked `ok`, or not sampled in an accepted batch, become derivations, recorded with the model, the recipe version and the MachineFriends task id.
   - Failed items return alone with `--rigor thorough` (a second model checks every item).
   - After 3 attempts an item is parked for you (`muninn work retry`).
   - The checker's reasons are not stored, since they can quote content.

`muninn work install` makes the vault a MachineFriends chore (`muninn work tick` every 30 minutes, chaining while there's work). Each tick collects a finished batch, plans any new items, and submits the next batch. It never waits.

Recipes to add as readers arrive:
- `document-classify` (text; extracted PDF/scan text): doc_type enum, date, parties, amounts, finance yes/no. Finance documents are handed to fin.
- `photo-day` (vision, fast model): the day's photos as a whole-input task, giving scene, caption, place hints and an event label.
- Photo descriptions could reuse what an existing MachineFriends photo chore (e.g. an S3 vault chore) already produced.
- `activity-week` (text over structured data): a weekly digest of Strava/location data for the timeline.

## Bringing in the my_google_life pilot

1. Copy the original mbox into the inbox. The Gmail adapter keeps every message, including the bulk mail and receipts the pilot dropped. Those become tags, not deletions.
2. Copy `out/summaries.jsonl` into the inbox. Its 26k summaries become derivations (`pilot-v1`) and attach to their emails through the pilot's own thread keys, which the adapter rebuilds:
   - `thread_key` = the clean key: first References, else In-Reply-To, else Message-ID, plus "gchat:<partner>" for Google Chat logs.
   - `alt_key` = the first-pass key, which also falls back to the subject.
3. Later, re-summarize selectively with newer local models. New versions sit next to the old ones.
