// Package cli implements the muninn command line.
//
// Rule for every command here: output is content-free. Counts, dates,
// provider names, sizes, hashes and ids are fine; subjects, names, bodies,
// file contents are not. Commands that show content (a future `ask`) are
// kept separate so tools and agents can be denied them.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/baldur/muninn/internal/catalog"
	"github.com/baldur/muninn/internal/ingest"
	"github.com/baldur/muninn/internal/ledger"
	"github.com/baldur/muninn/internal/sniff"
	"github.com/baldur/muninn/internal/vault"
)

const usage = `muninn: gather what the internet knows about you into a local, private archive.

Usage: muninn <command> [flags]

  init                    create the vault (default ~/muninn-vault, or $MUNINN_VAULT)
  status                  one screen: inbox, sources, items, enrichment, what's due
  sources [--all]         each source: last pulled, years covered, items, next pull
  inbox                   files waiting in the inbox, their size and what they are
  ingest [--pulled DATE] [--account NAME]
                          move inbox files into the vault and the ledger
  coverage [--by kind] [--source NAME]
                          items per year as a heatmap; --source shows months
  request PROVIDER [--date DATE] [--account NAME] [--note TEXT]
                          record that you asked a provider for your data
  providers               where to request each provider's data
  raw [--verify]          where each export's raw files are (vault, an external raw_root, missing)
  reprocess [--all]       read stored exports again with today's readers (no duplicates)
  sniff FILE|DIR [--depth N] [--entry PATH]
                          a file's structure (keys, columns, counts), never its values:
                          safe to share when a reader for a new format is needed
  work ...                enrich with local models via MachineFriends (muninn work for more)

Every command takes --vault PATH. Output never includes archive content.
`

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	cmd, rest := args[0], args[1:]
	fn, ok := commands[cmd]
	if !ok {
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usage)
		return 2
	}
	if err := fn(rest, stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "muninn:", err)
		return 1
	}
	return 0
}

var commands = map[string]func([]string, io.Writer) error{
	"init":      cmdInit,
	"status":    cmdStatus,
	"sources":   cmdSources,
	"inbox":     cmdInbox,
	"ingest":    cmdIngest,
	"coverage":  cmdCoverage,
	"request":   cmdRequest,
	"providers": cmdProviders,
	"work":      cmdWork,
	"reprocess": cmdReprocess,
	"sniff":     cmdSniff,
	"raw":       cmdRaw,
}

type env struct {
	v *vault.Vault
	l *ledger.Ledger
}

func (e *env) Close() { e.l.Close() }

func newFlags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	vp := fs.String("vault", "", "vault path (default $MUNINN_VAULT or ~/muninn-vault)")
	return fs, vp
}

// parse lets flags come before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func open(vaultFlag string) (*env, error) {
	root, err := vault.Resolve(vaultFlag)
	if err != nil {
		return nil, err
	}
	v, err := vault.Open(root)
	if err != nil {
		return nil, err
	}
	l, err := ledger.Open(v.Ledger())
	if err != nil {
		return nil, err
	}
	return &env{v: v, l: l}, nil
}

func cmdInit(args []string, out io.Writer) error {
	fs, vp := newFlags("init")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	root, err := vault.Resolve(*vp)
	if err != nil {
		return err
	}
	v, err := vault.Init(root)
	if err != nil {
		return err
	}
	l, err := ledger.Open(v.Ledger())
	if err != nil {
		return err
	}
	l.Close()
	fmt.Fprintf(out, "vault ready at %s\n\nnext:\n  edit %s (your name and email addresses)\n  drop exports into %s\n  muninn inbox; muninn ingest\n",
		root, v.Path("config.toml"), v.Inbox())
	return nil
}

// ---- sources ----

type sourceRow struct {
	Provider, Account string
	LastPulled        string
	Exports           int
	Items, Derivs     int
	MinYear, MaxYear  int
	Statuses          string
	OpenRequest       string
}

func loadSources(e *env) ([]sourceRow, error) {
	rows, err := e.l.DB.Query(`
		SELECT x.provider, x.account, max(x.pulled_at), count(*), group_concat(DISTINCT x.status),
		  (SELECT count(*) FROM items i JOIN exports y ON y.id = i.export_id WHERE y.provider = x.provider AND y.account = x.account),
		  (SELECT count(*) FROM derivations d JOIN exports y ON y.id = d.export_id WHERE y.provider = x.provider AND y.account = x.account),
		  (SELECT coalesce(min(i.year), 0) FROM items i JOIN exports y ON y.id = i.export_id WHERE y.provider = x.provider AND y.account = x.account),
		  (SELECT coalesce(max(i.year), 0) FROM items i JOIN exports y ON y.id = i.export_id WHERE y.provider = x.provider AND y.account = x.account)
		FROM exports x GROUP BY x.provider, x.account ORDER BY x.provider, x.account`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sourceRow
	for rows.Next() {
		var r sourceRow
		if err := rows.Scan(&r.Provider, &r.Account, &r.LastPulled, &r.Exports, &r.Statuses, &r.Items, &r.Derivs, &r.MinYear, &r.MaxYear); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Open requests: providers asked but not delivered yet.
	reqs, err := e.l.DB.Query(`SELECT provider, account, min(requested_at) FROM requests WHERE export_id IS NULL GROUP BY provider, account`)
	if err != nil {
		return nil, err
	}
	defer reqs.Close()
	for reqs.Next() {
		var p, a, d string
		if err := reqs.Scan(&p, &a, &d); err != nil {
			return nil, err
		}
		found := false
		for i := range out {
			if out[i].Provider == p && out[i].Account == a {
				out[i].OpenRequest, found = d, true
			}
		}
		if !found {
			out = append(out, sourceRow{Provider: p, Account: a, OpenRequest: d})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Account < out[j].Account
	})
	return out, reqs.Err()
}

func cadence(e *env, provider string) int {
	if m, ok := e.v.Config.Cadence[provider]; ok {
		return m
	}
	if p, ok := catalog.Get(provider); ok {
		return p.CadenceMonths
	}
	return 0
}

func prettyDate(d string) string {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return d
	}
	return t.Format("2 Jan 2006")
}

func nextPull(e *env, r sourceRow, now time.Time) string {
	if r.OpenRequest != "" {
		days := int(now.Sub(mustDate(r.OpenRequest)).Hours() / 24)
		s := fmt.Sprintf("requested %s (%dd ago)", prettyDate(r.OpenRequest), days)
		if days > 30 {
			s += " LATE"
		}
		return s
	}
	months := cadence(e, r.Provider)
	if months == 0 || r.LastPulled == "" {
		return "-"
	}
	due := mustDate(r.LastPulled).AddDate(0, months, 0)
	if due.Before(now) {
		return "DUE since " + due.Format("2 Jan 2006")
	}
	return due.Format("2 Jan 2006")
}

func mustDate(d string) time.Time {
	t, _ := time.Parse("2006-01-02", d)
	return t
}

func cmdSources(args []string, out io.Writer) error {
	fs, vp := newFlags("sources")
	all := fs.Bool("all", false, "also list known providers you have not gathered yet")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	rows, err := loadSources(e)
	if err != nil {
		return err
	}
	now := time.Now()
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SOURCE\tACCOUNT\tLAST PULLED\tCOVERS\tCONTENTS\tSTATUS\tNEXT PULL")
	have := map[string]bool{}
	for _, r := range rows {
		have[r.Provider] = true
		pulled, covers := "-", "-"
		if r.LastPulled != "" {
			pulled = prettyDate(r.LastPulled)
		}
		if r.MinYear > 0 {
			covers = fmt.Sprintf("%d–%d", r.MinYear, r.MaxYear)
			if r.MinYear == r.MaxYear {
				covers = fmt.Sprint(r.MinYear)
			}
		}
		contents := "-"
		switch {
		case r.Items > 0 && r.Derivs > 0:
			contents = fmt.Sprintf("%s items, %s derived", num(r.Items), num(r.Derivs))
		case r.Items > 0:
			contents = num(r.Items) + " items"
		case r.Derivs > 0:
			contents = num(r.Derivs) + " derived"
		}
		status := r.Statuses
		if status == "" {
			status = "awaiting"
		}
		if r.Exports > 1 {
			status = fmt.Sprintf("%s (%d exports)", status, r.Exports)
		}
		acct := r.Account
		if acct == "" {
			acct = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Provider, acct, pulled, covers, contents, status, nextPull(e, r, now))
	}
	if *all {
		for _, p := range catalog.Providers {
			if have[p.ID] || p.RequestURL == "" {
				continue
			}
			fmt.Fprintf(tw, "%s\t-\t-\t-\t-\tnot requested\tmuninn providers\n", p.ID)
		}
	}
	tw.Flush()
	if len(rows) == 0 && !*all {
		fmt.Fprintln(out, "\nnothing gathered yet: `muninn providers` lists where to ask, `muninn request NAME` records that you did")
	}
	return nil
}

// ---- inbox ----

func cmdInbox(args []string, out io.Writer) error {
	fs, vp := newFlags("inbox")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	files, err := ingest.ListInbox(e.v, e.l)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		fmt.Fprintf(out, "inbox is empty (%s)\n", e.v.Inbox())
		return nil
	}
	var total int64
	dups := 0
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "FILE\tSIZE\tLOOKS LIKE\tSHA256\tNOTE")
	for _, f := range files {
		total += f.Size
		note := "new"
		if f.Duplicate {
			note, dups = "already gathered", dups+1
		}
		if f.Dir {
			note += fmt.Sprintf(" (folder, %s files)", num(f.Files))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", f.Rel, ingest.HumanSize(f.Size), f.Adapter, strings.TrimPrefix(f.SHA256, "dir:")[:12], note)
	}
	tw.Flush()
	fmt.Fprintf(out, "\n%d files, %s", len(files), ingest.HumanSize(total))
	if dups > 0 {
		fmt.Fprintf(out, ", %d already gathered", dups)
	}
	fmt.Fprintln(out, "\nrun `muninn ingest` to take them in")
	return nil
}

func inboxSummary(e *env) (int, int64) {
	var n int
	var size int64
	_ = walkFiles(e.v.Inbox(), func(sz int64) { n++; size += sz })
	return n, size
}

func walkFiles(root string, fn func(int64)) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, d := range entries {
		if strings.HasPrefix(d.Name(), ".") {
			continue
		}
		p := root + string(os.PathSeparator) + d.Name()
		if d.IsDir() {
			_ = walkFiles(p, fn)
			continue
		}
		if info, err := d.Info(); err == nil {
			fn(info.Size())
		}
	}
	return nil
}

// ---- ingest ----

func cmdIngest(args []string, out io.Writer) error {
	fs, vp := newFlags("ingest")
	pulled := fs.String("pulled", "", "date you got these exports, YYYY-MM-DD (default: each file's modification date)")
	account := fs.String("account", "", "account these exports belong to, e.g. work or personal")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *pulled != "" {
		if _, err := time.Parse("2006-01-02", *pulled); err != nil {
			return fmt.Errorf("--pulled: want YYYY-MM-DD")
		}
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	results, err := ingest.Ingest(ctx, e.v, e.l, ingest.Options{
		PulledAt: *pulled, Account: *account,
		Progress: func(s string) { fmt.Fprintln(out, s) },
	})
	for _, r := range results {
		line := fmt.Sprintf("%-10s %s", r.Status, r.File)
		switch r.Status {
		case "ingested":
			line += fmt.Sprintf(" → %s: %s new items", r.Provider, num(r.Items))
			if r.SeenItems > 0 {
				line += fmt.Sprintf(", %s already known", num(r.SeenItems))
			}
			if r.Derivations > 0 {
				line += fmt.Sprintf(", %s derivations", num(r.Derivations))
			}
		case "stored":
			line += fmt.Sprintf(" → %s: kept in raw/, no extractor yet (%s)", r.Provider, r.Adapter)
		case "duplicate":
			line += " → already gathered, moved to processed/duplicates"
		}
		if r.Err != nil {
			line += ": " + r.Err.Error()
		}
		fmt.Fprintln(out, line)
	}
	if len(results) == 0 && err == nil {
		fmt.Fprintln(out, "inbox is empty")
	}
	return err
}

// ---- reprocess / sniff ----

func cmdReprocess(args []string, out io.Writer) error {
	fs, vp := newFlags("reprocess")
	all := fs.Bool("all", false, "every export, not just those stored without a reader or failed")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	var statuses []string
	if *all {
		statuses = []string{"stored", "failed", "extracting", "ingested"}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	results, err := ingest.Reprocess(ctx, e.v, e.l, statuses, func(s string) { fmt.Fprintln(out, s) })
	for _, r := range results {
		line := fmt.Sprintf("%-10s export %d → %s: %s new items", r.Status, r.ExportID, r.Provider, num(r.Items))
		if r.SeenItems > 0 {
			line += fmt.Sprintf(", %s already known", num(r.SeenItems))
		}
		if r.Err != nil {
			line += ": " + r.Err.Error()
		}
		fmt.Fprintln(out, line)
	}
	if len(results) == 0 && err == nil {
		fmt.Fprintln(out, "nothing to reprocess")
	}
	return err
}

func cmdSniff(args []string, out io.Writer) error {
	fs, _ := newFlags("sniff")
	depth := fs.Int("depth", 2, "folder depth to show inside zips (deeper names are often personal)")
	entry := fs.String("entry", "", "look only at this entry inside a zip")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: muninn sniff FILE")
	}
	return sniff.File(out, pos[0], sniff.Options{Depth: *depth, Entry: *entry})
}

// ---- request / providers ----

func cmdRequest(args []string, out io.Writer) error {
	fs, vp := newFlags("request")
	date := fs.String("date", time.Now().Format("2006-01-02"), "when you asked, YYYY-MM-DD")
	account := fs.String("account", "", "which account")
	note := fs.String("note", "", "a note, e.g. what you asked for")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: muninn request PROVIDER [--date YYYY-MM-DD]")
	}
	if _, err := time.Parse("2006-01-02", *date); err != nil {
		return fmt.Errorf("--date: want YYYY-MM-DD")
	}
	provider := strings.ToLower(pos[0])
	if _, ok := catalog.Get(provider); !ok {
		fmt.Fprintf(out, "note: %q is not in the catalog; recording it anyway\n", provider)
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	if _, err := e.l.DB.Exec("INSERT INTO requests(provider, account, requested_at, note) VALUES (?, ?, ?, ?)",
		provider, *account, *date, *note); err != nil {
		return err
	}
	fmt.Fprintf(out, "recorded: asked %s for your data on %s\n", provider, prettyDate(*date))
	return nil
}

func cmdProviders(args []string, out io.Writer) error {
	fs, _ := newFlags("providers")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPROVIDER\tHOLDS\tPULL EVERY\tREAD BY\tREQUEST AT")
	for _, p := range catalog.Providers {
		if p.RequestURL == "" && p.CadenceMonths == 0 {
			continue
		}
		every, reader, url := "-", p.Adapter, p.RequestURL
		if p.CadenceMonths > 0 {
			every = fmt.Sprintf("%d months", p.CadenceMonths)
		}
		if reader == "" {
			reader = "(kept, reader to come)"
		}
		if url == "" {
			url = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, p.Name, p.Kind, every, reader, url)
	}
	return tw.Flush()
}

func num(n int) string {
	s := fmt.Sprint(n)
	if n < 1000 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
