# muninn

*Muninn is Odin's raven of memory: each day it flies out over the world and
comes back to tell him what it saw.*

muninn gathers what online services hold about you (Google Takeout, Strava,
Facebook, Apple, your bank's exports, loose documents, photo libraries) into
one local, private archive. It keeps track of where every piece came from
and how much of your life each source covers. It lets **local models** read
and enrich the archive, so you can ask about your own story and get answers
with sources.

Nothing leaves your machine. The code is generic. Your data lives in your
own vault, outside this repository.

## How it works

```
exports ──► inbox/ ──► raw/ (immutable, by hash) ──► ledger: items ──► local models ──► search, timeline, memoir
                                                       ▲                 (summaries, captions,
                     photo vaults, S3 (indexed in place)┘                 transcripts, labels)
```

- **Inbox.** Drop any export in `~/muninn-vault/inbox/` and run `muninn ingest`. Each file is hashed, so the same export twice is recognised. A newer export of the same account adds only what is new.
- **Provenance.** Every item records its export, raw file and position in that file. Every model output records the model and prompt version that made it.
- **Coverage.** `muninn coverage` shows how many items each source has per year, so the gaps in your record are visible.
- **Content-free output.** The CLI prints counts, dates and ids, never the content of your archive. That keeps it safe to run in shared terminals and to hand to automation.

## Quick start

```sh
make install                 # Go 1.26+, installs ~/.local/bin/muninn
muninn init                  # creates ~/muninn-vault (or $MUNINN_VAULT)
muninn providers             # where to request your data from each service
muninn request google        # note that you asked; `sources` reminds you if it's late
# ...download the exports into ~/muninn-vault/inbox/
muninn inbox                 # what's waiting and what it looks like
muninn ingest --pulled 2026-06-15
muninn sources               # last pulled, years covered, next pull due
muninn coverage              # items per year, per source
muninn status

muninn work install          # let MachineFriends enrich it with local models
muninn work status
```

## What it reads today

- Gmail mbox (Takeout): one item per message, with attachments' names and hashes and thread keys.
- Strava export: activities.
- my_google_life pilot `summaries.jsonl`: imported as model-made summaries that attach to their emails.
- Google Takeout zips, documents and anything else are kept safely in `raw/` until a reader for them exists.

See [docs/design.md](docs/design.md) for the architecture and the roadmap (local-model enrichment through [MachineFriends](https://github.com/baldur/machinefriends), hybrid search, photos and video, finance via a local finance tool).
