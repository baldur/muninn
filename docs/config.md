# config.toml

`muninn init` writes `<vault>/config.toml`. It lives in the vault, never
in the repository. Every key is optional.

```toml
# Who you are. owner_emails decides which emails are yours, which matters for
# routing: threads you took part in are summarised first and in full.
owner_name = "..."
owner_emails = ["you@example.com", "old-address@example.org"]

# fin integration. Nothing is copied unless both are set.
# fin_home = "~/finance"
fin_handoff = false

# Other places raw exports live once moved off the vault's disk. Each root
# mirrors raw/ (raw/google/2026-06-15-ab12cd34 → <root>/google/2026-06-15-ab12cd34).
# raw_roots = ["/Volumes/archive/muninn-raw"]

# What runs the model work.
[engine]
kind = "machinefriends"          # or "ollama"
# ollama_host = "http://localhost:11434"   # must be this machine
# text_model = "qwen3-next:80b-a3b-instruct-q4_K_M"
# vision_model = "gemma4:26b"

# Pin a model per recipe (MachineFriends model names, e.g. "local-big").
# Only local models are ever used; a cloud model named here is ignored.
[models]
# email-conversation = "local-big"
# image-describe = "local-gemma4"

# Months between pulls per provider, overriding the catalog defaults
# (see `muninn providers`). `muninn sources` shows when each is due.
[cadence_months]
# strava = 3
# google = 6
```

Environment:
- `MUNINN_VAULT`: the vault path (default `~/muninn-vault`); `--vault` on any command overrides it
- `MF_BIN`: the MachineFriends binary, if it isn't on `PATH`
