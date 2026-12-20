# muninn

A local, private archive of everything online services hold about a person
(email, photos, activities, finance, documents), built through an inbox and
enriched by local models, so it can tell that person's story with sources.
Code is public and generic; each person's data lives in their own vault.

## The privacy rule (read first)

**Claude never reads archive data.** Only local models do. Claude works on
code, schemas, prompts, plans and synthetic fixtures.

- Never read, grep, cat, head, sample or query the vault (`~/muninn-vault` or
  `$MUNINN_VAULT`), mbox files, pilot outputs (`../my_google_life/out`), or
  fin's data, not even to debug. `.claude/hooks/guard-vault.sh` and the
  deny rules in `.claude/settings.json` enforce this; don't work around them.
- Claude may run content-free commands on the real vault: `muninn status`,
  `sources`, `inbox`, `coverage`, `providers`, `--help`. Never `ask`, `show`,
  `export`, or `fin` beyond `--help` and `qa`. Never `machinefriends show/wait/log`
  or anything under `~/.machinefriends/tasks`: task results quote archive content.
- MachineFriends work from muninn is always `--local-only`, in a vault whose
  `.machinefriends.json` says `"cloud": "never"`. `CheckCaps` and `ManifestOK` refuse
  otherwise; keep it that way.
- When a real format is unknown, ask the user to run a content-free sniff
  (field names, types, counts) and decide what to paste.
- Every CLI command's output must stay content-free: counts, dates, sizes,
  hashes, ids and provider names only. Errors that might quote content go to
  `<vault>/logs/`, never to stdout. `TestEndToEnd` checks for leaks: keep it.
- Never run anything against the real fin home or another tool's inbox from tests or scratch vaults: scratch vaults get configs without fin_home.
- Test data is invented (example.com addresses, fake names), in
  `internal/fixtures` or inline in tests.
- No personal names, emails or absolute paths in committed code;
  `scripts/check-private.sh` runs as the pre-commit hook (`make hooks`).

## Layout

- `cmd/muninn`: entry point.
- `internal/cli`: commands (`status`, `sources`, `inbox`, `ingest`, `coverage`, `request`, `providers`).
- `internal/ingest`: inbox → raw/ → ledger; hashing, dedupe, extraction loop.
- `internal/adapters`: one file per source format (gmail, takeout, strava, documents, pilot), plus `archive.go` (any other zip, unpacked; entries read like loose files) and `records.go` (JSON/CSV cut into model-sized slices for records-describe). `Detect(*Probe)` plus a streaming `Extract`. See docs/adapters.md.
- `internal/sniff`: structure-only description of exports. Its test checks that no values leak; keep it that way.
- `internal/ledger`: SQLite (ncruces/go-sqlite3, pure Go). `schema.sql` is migration 1; add migrations to the slice and never edit a shipped one.
- `internal/vault`: vault path, layout and `config.toml`.
- `internal/catalog`: known providers, where to request data, and pull cadence.
- `internal/work`: the work pipeline (triage → route → package → MachineFriends → collect). `recipes.go` defines goals and schemas, so bump `Version` when one changes. `mf.go` holds the MachineFriends client contract (1.x) and model picking (local models only, never cloud). `ollama.go` is the direct engine behind the same interface. `trial.go` measures models per recipe (counts and timings only; trial output is never stored). `files.go` handles documents and images, plus the opt-in fin handoff (never default it on).
- `docs/design.md`: architecture and the roadmap.

## Conventions

- Raw files are immutable, and everything else can be rebuilt from them.
- Items are unique on `(provider, external_id)`, so newer exports only add what's new.
- Derivations record their model and prompt version and are never overwritten (new versions sit alongside).
- Adapters keep everything (bulk mail, receipts). Filtering is done with tags at query time, not deletion.
- Adapters built from docs, not real exports, say so in their doc comment.

## Commands

```sh
make test        # go test ./...
make build       # bin/muninn
make install     # ~/.local/bin/muninn
make hooks       # install the pre-commit privacy check
```
