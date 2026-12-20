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
	Models      map[string]string `toml:"models"` // recipe -> MachineFriends model name, overriding the automatic pick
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
fin_home = "~/finance"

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
