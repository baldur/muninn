// Package vault locates and lays out a person's data vault: the folder,
// outside the code repository, that holds everything muninn gathers.
//
//	<vault>/
//	  config.toml   who you are, refresh cadences
//	  ledger.db     the SQLite ledger
//	  inbox/        drop exports here
//	  raw/          immutable originals, raw/<provider>/<date>-<hash>/
//	  processed/    duplicates moved out of the inbox
//	  logs/         detailed errors (may contain content; for you, not for tools)
package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

const DefaultDirName = "muninn-vault"

type Config struct {
	OwnerName   string            `toml:"owner_name"`
	OwnerEmails []string          `toml:"owner_emails"`
	Cadence     map[string]int    `toml:"cadence_months"` // provider -> months between pulls
	FinHome     string            `toml:"fin_home"`
	FinHandoff  bool              `toml:"fin_handoff"`  // copy financial documents into fin's inbox; off unless set, and needs fin_home
	Models      map[string]string `toml:"models"`       // recipe -> MachineFriends model name, overriding the automatic pick
	Skip        []string          `toml:"skip_recipes"` // recipes whose units stay planned but are never submitted
	Turns       []string          `toml:"take_turns"`   // recipes that take turns, batch by batch, whatever their priority
	RawRoots    []string          `toml:"raw_roots"`    // other places raw/ exports may live (an external drive)
	Engine      Engine            `toml:"engine"`
}

// Engine says what runs the model work: MachineFriends (default) or a
// local Ollama server directly.
type Engine struct {
	Kind        string `toml:"kind"`         // "machinefriends" (default) or "ollama"
	OllamaHost  string `toml:"ollama_host"`  // default http://localhost:11434
	TextModel   string `toml:"text_model"`   // ollama engine: model for text recipes
	VisionModel string `toml:"vision_model"` // ollama engine: model for image recipes
}

type Vault struct {
	Root   string
	Config Config
}

// Resolve picks the vault path: explicit flag, then $MUNINN_VAULT, then ~/muninn-vault.
func Resolve(flagPath string) (string, error) {
	if flagPath != "" {
		return filepath.Abs(flagPath)
	}
	if p := os.Getenv("MUNINN_VAULT"); p != "" {
		return filepath.Abs(p)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, DefaultDirName), nil
}

func (v *Vault) Path(parts ...string) string {
	return filepath.Join(append([]string{v.Root}, parts...)...)
}

// RawFile finds an export's raw path (as the ledger records it, "raw/...")
// in the vault or, once moved, under one of raw_roots, which mirror the
// vault's raw/ layout. It returns the vault path if none has it, and
// whether it was found.
func (v *Vault) RawFile(rel string) (string, bool) {
	p := v.Path(rel)
	if _, err := os.Stat(p); err == nil {
		return p, true
	}
	sub, err := filepath.Rel("raw", rel)
	if err != nil || sub == ".." || filepath.IsAbs(sub) || len(sub) >= 2 && sub[:2] == ".." {
		return p, false
	}
	for _, root := range v.Config.RawRoots {
		q := filepath.Join(expandHome(root), sub)
		if _, err := os.Stat(q); err == nil {
			return q, true
		}
	}
	return p, false
}

func expandHome(p string) string {
	if len(p) >= 2 && p[:2] == "~/" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func (v *Vault) Inbox() string     { return v.Path("inbox") }
func (v *Vault) Raw() string       { return v.Path("raw") }
func (v *Vault) Processed() string { return v.Path("processed") }
func (v *Vault) Logs() string      { return v.Path("logs") }
func (v *Vault) Ledger() string    { return v.Path("ledger.db") }

var ErrNoVault = errors.New("no vault here: run `muninn init` first")

// Open loads an existing vault.
func Open(root string) (*Vault, error) {
	if _, err := os.Stat(filepath.Join(root, "config.toml")); err != nil {
		return nil, fmt.Errorf("%s: %w", root, ErrNoVault)
	}
	v := &Vault{Root: root}
	if _, err := toml.DecodeFile(v.Path("config.toml"), &v.Config); err != nil {
		return nil, fmt.Errorf("config.toml: %w", err)
	}
	return v, nil
}

const configTemplate = `# muninn vault configuration. This file stays in the vault, never in the repo.

# Your name and the addresses that are "you" across sources.
owner_name = ""
owner_emails = []

# Where the fin tool keeps its data (financial documents are handed to it).
# Both must be set for anything to be handed over; nothing is assumed.
# fin_home = "~/finance"
# Copy statements, payslips, receipts and bills into fin's inbox once classified.
fin_handoff = false

# Where raw exports may live once moved off this disk. Each root mirrors
# the vault's raw/ folder: move raw/google/2026-06-15-ab12cd34 to
# /Volumes/archive/muninn-raw/google/2026-06-15-ab12cd34 and list
# "/Volumes/archive/muninn-raw" here. "muninn raw" shows where each export is.
# raw_roots = ["/Volumes/archive/muninn-raw"]

# What runs the model work. "machinefriends" schedules it around your use of
# the Mac and checks results with a second model; "ollama" calls a local
# Ollama server directly (run batches with "muninn work run").
[engine]
kind = "machinefriends"
# kind = "ollama"
# ollama_host = "http://localhost:11434"
# text_model = "qwen3-next:80b-a3b-instruct-q4_K_M"
# vision_model = "gemma4:26b"

# Recipes to leave out for now: their units stay planned, and come back
# when the recipe is taken off this list. For example newsletters and
# receipts (email-bulk):
# skip_recipes = ["email-bulk"]

# Recipes that take turns, batch by batch, instead of the higher-priority
# one going first until it is done. For example records and email:
# take_turns = ["records-describe", "email-conversation"]

# Which MachineFriends model handles each recipe. Leave empty to let muninn
# pick from what MachineFriends offers (local models only, always).
[models]
# email-conversation = "local-big"
# email-bulk = "local-big"

# Months between pulls per provider, overriding the catalog defaults.
[cadence_months]
# strava = 3
# google = 6
`

// Init creates the vault layout. It never overwrites an existing config.
func Init(root string) (*Vault, error) {
	for _, d := range []string{"", "inbox", "raw", "processed", "logs"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			return nil, err
		}
	}
	cfg := filepath.Join(root, "config.toml")
	if _, err := os.Stat(cfg); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(cfg, []byte(configTemplate), 0o600); err != nil {
			return nil, err
		}
	}
	return Open(root)
}
