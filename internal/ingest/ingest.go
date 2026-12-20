// Package ingest moves files from the inbox into the vault and the ledger.
//
// Every message it returns is content-free (counts, hashes, ids, provider
// names): file contents never reach the terminal. Detailed errors, which may
// quote content, go to <vault>/logs/.
package ingest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/baldur/muninn/internal/adapters"
	"github.com/baldur/muninn/internal/ledger"
	"github.com/baldur/muninn/internal/vault"
)

type InboxFile struct {
	Path      string // absolute
	Rel       string // relative to the inbox
	Size      int64
	SHA256    string
	Adapter   string
	Provider  string
	Duplicate bool // already in the ledger
	Dir       bool // an unpacked export folder, ingested as one export
	Files     int  // files in it, for a folder
}

// ListInbox scans the inbox. Hashes are cached by (path, size, mtime).
func ListInbox(v *vault.Vault, l *ledger.Ledger) ([]InboxFile, error) {
	var out []InboxFile
	err := filepath.WalkDir(v.Inbox(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() && p != v.Inbox() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			// A recognised export folder directly in the inbox (an unpacked
			// Takeout) is one export. Other folders are walked file by file.
			if filepath.Dir(p) != v.Inbox() {
				return nil
			}
			a, err := adapters.Detect(p)
			if err != nil || !adapters.DirAdapters[a.Name()] {
				return nil
			}
			rel, _ := filepath.Rel(v.Inbox(), p)
			sum, size, n, err := DirFingerprint(p)
			if err != nil {
				return err
			}
			f := InboxFile{Path: p, Rel: rel, Size: size, SHA256: sum, Adapter: a.Name(), Provider: a.Provider(), Dir: true, Files: n}
			var c int
			if err := l.DB.QueryRow("SELECT count(*) FROM exports WHERE sha256 = ?", sum).Scan(&c); err != nil {
				return err
			}
			f.Duplicate = c > 0
			out = append(out, f)
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(v.Inbox(), p)
		sum, err := cachedHash(l, p, info)
		if err != nil {
			return err
		}
		f := InboxFile{Path: p, Rel: rel, Size: info.Size(), SHA256: sum}
		var n int
		if err := l.DB.QueryRow("SELECT count(*) FROM exports WHERE sha256 = ?", sum).Scan(&n); err != nil {
			return err
		}
		f.Duplicate = n > 0
		if a, err := adapters.Detect(p); err == nil {
			f.Adapter, f.Provider = a.Name(), a.Provider()
		}
		out = append(out, f)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, err
}

func cachedHash(l *ledger.Ledger, path string, info fs.FileInfo) (string, error) {
	var sum string
	err := l.DB.QueryRow("SELECT sha256 FROM inbox_hashes WHERE path = ? AND size = ? AND mtime = ?",
		path, info.Size(), info.ModTime().UnixNano()).Scan(&sum)
	if err == nil {
		return sum, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	sum, err = HashFile(path)
	if err != nil {
		return "", err
	}
	_, err = l.DB.Exec("INSERT OR REPLACE INTO inbox_hashes(path, size, mtime, sha256) VALUES (?, ?, ?, ?)",
		path, info.Size(), info.ModTime().UnixNano(), sum)
	return sum, err
}

// DirFingerprint identifies an export folder by its file list: relative
// paths and sizes, not contents (hashing hundreds of GB on every `inbox`
// would be slow). The same folder moved elsewhere has the same fingerprint.
func DirFingerprint(root string) (sum string, size int64, files int, err error) {
	type ent struct {
		rel  string
		size int64
	}
	var es []ent
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		es = append(es, ent{filepath.ToSlash(rel), info.Size()})
		return nil
	})
	if err != nil {
		return "", 0, 0, err
	}
	sort.Slice(es, func(i, j int) bool { return es[i].rel < es[j].rel })
	h := sha256.New()
	for _, e := range es {
		fmt.Fprintf(h, "%s\x00%d\n", e.rel, e.size)
		size += e.size
	}
	return "dir:" + hex.EncodeToString(h.Sum(nil)), size, len(es), nil
}

// writeManifest records a folder export's file list (path, size) next to
// it in raw/, so a copy on another drive can be checked later.
func writeManifest(root, dst string) error {
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		fmt.Fprintf(&b, "%s\t%d\n", filepath.ToSlash(rel), info.Size())
		return nil
	})
	if err != nil {
		return err
	}
	return os.WriteFile(dst, []byte(b.String()), 0o600)
}

func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type Options struct {
	PulledAt string // YYYY-MM-DD; default: the file's modification date
	Account  string
	Progress func(string) // content-free progress lines
}

type Result struct {
	File        string
	Provider    string
	Adapter     string
	ExportID    int64
	Status      string // ingested | stored | duplicate | failed
	Items       int    // new items
	SeenItems   int    // items already in the ledger from an earlier export
	Derivations int
	Err         error // content-free summary; details in the log
}

// Ingest processes every file in the inbox.
func Ingest(ctx context.Context, v *vault.Vault, l *ledger.Ledger, opt Options) ([]Result, error) {
	files, err := ListInbox(v, l)
	if err != nil {
		return nil, err
	}
	var results []Result
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		results = append(results, ingestOne(ctx, v, l, f, opt))
	}
	return results, nil
}

func ingestOne(ctx context.Context, v *vault.Vault, l *ledger.Ledger, f InboxFile, opt Options) Result {
	res := Result{File: f.Rel, Provider: f.Provider, Adapter: f.Adapter}
	if f.Duplicate {
		dst := filepath.Join(v.Processed(), "duplicates", time.Now().Format("2006-01-02"), f.Rel)
		if err := moveFile(f.Path, dst); err != nil {
			res.Status, res.Err = "failed", err
			return res
		}
		res.Status = "duplicate"
		return res
	}
	a, err := adapters.Detect(f.Path)
	if err != nil {
		res.Status, res.Err = "failed", err
		return res
	}
	info, err := os.Stat(f.Path)
	if err != nil {
		res.Status, res.Err = "failed", err
		return res
	}
	pulled := opt.PulledAt
	if pulled == "" {
		pulled = info.ModTime().Format("2006-01-02")
	}

	short := strings.TrimPrefix(f.SHA256, "dir:")[:8]
	relRaw := filepath.Join("raw", a.Provider(), pulled+"-"+short, filepath.Base(f.Path))
	if err := moveFile(f.Path, v.Path(relRaw)); err != nil {
		res.Status, res.Err = "failed", err
		return res
	}
	if f.Dir {
		if err := writeManifest(v.Path(relRaw), v.Path(relRaw)+".manifest.tsv"); err != nil {
			logError(v, 0, err)
		}
	}
	_, _ = l.DB.Exec("DELETE FROM inbox_hashes WHERE path = ?", f.Path)

	r, err := l.DB.Exec(`INSERT INTO exports(sha256, provider, account, adapter, original_name, raw_path, size, pulled_at, ingested_at, status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'extracting')`,
		f.SHA256, a.Provider(), opt.Account, a.Name(), filepath.Base(f.Path), relRaw, f.Size, pulled, time.Now().Format(time.RFC3339))
	if err != nil {
		res.Status, res.Err = "failed", err
		return res
	}
	res.ExportID, _ = r.LastInsertId()
	if opt.Progress != nil {
		opt.Progress(fmt.Sprintf("export %d: %s via %s (%s)", res.ExportID, f.Rel, a.Name(), humanSize(f.Size)))
	}

	newItems, seen, derivs, err := Extract(ctx, v, l, a, res.ExportID, a.Provider(), v.Path(relRaw), opt.Progress)
	res.Items, res.SeenItems, res.Derivations = newItems, seen, derivs
	status := "ingested"
	errText := ""
	switch {
	case errors.Is(err, adapters.ErrNoExtractor):
		status = "stored"
	case err != nil:
		status = "failed"
		errText = logError(v, res.ExportID, err)
		res.Err = fmt.Errorf("extraction failed; details in %s", errText)
	}
	res.Status = status
	_, _ = l.DB.Exec("UPDATE exports SET status = ?, item_count = ?, deriv_count = ?, error = ? WHERE id = ?",
		status, newItems, derivs, errText, res.ExportID)
	// An export that arrives fulfils the oldest open request for its provider.
	_, _ = l.DB.Exec(`UPDATE requests SET export_id = ? WHERE id = (
		SELECT id FROM requests WHERE provider = ? AND export_id IS NULL ORDER BY requested_at LIMIT 1)`,
		res.ExportID, a.Provider())
	return res
}

// Reprocess runs the current readers again over exports already in raw/:
// by default those that were only stored (no reader at the time) or failed.
// Items already in the ledger are not duplicated.
func Reprocess(ctx context.Context, v *vault.Vault, l *ledger.Ledger, statuses []string, progress func(string)) ([]Result, error) {
	if len(statuses) == 0 {
		statuses = []string{"stored", "failed", "extracting"}
	}
	q := "SELECT id, provider, raw_path, original_name FROM exports WHERE status IN (" +
		strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + ") ORDER BY id"
	args := make([]any, len(statuses))
	for i, s := range statuses {
		args[i] = s
	}
	rows, err := l.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	type exp struct {
		id             int64
		provider, path string
		name           string
	}
	var exps []exp
	for rows.Next() {
		var e exp
		rows.Scan(&e.id, &e.provider, &e.path, &e.name)
		exps = append(exps, e)
	}
	rows.Close()
	var results []Result
	for _, e := range exps {
		res := Result{File: e.name, ExportID: e.id, Provider: e.provider}
		rawFile, _ := v.RawFile(e.path)
		a, err := adapters.Detect(rawFile)
		if err != nil {
			res.Status, res.Err = "failed", err
			results = append(results, res)
			continue
		}
		res.Adapter = a.Name()
		if progress != nil {
			progress(fmt.Sprintf("export %d: %s via %s", e.id, e.name, a.Name()))
		}
		n, seen, d, err := Extract(ctx, v, l, a, e.id, a.Provider(), rawFile, progress)
		res.Items, res.SeenItems, res.Derivations = n, seen, d
		status, errText := "ingested", ""
		switch {
		case errors.Is(err, adapters.ErrNoExtractor):
			status = "stored"
		case err != nil:
			status = "failed"
			errText = logError(v, e.id, err)
			res.Err = fmt.Errorf("extraction failed; details in %s", errText)
		}
		res.Status = status
		l.DB.ExecContext(ctx, `UPDATE exports SET status = ?, adapter = ?, provider = ?, item_count = item_count + ?, deriv_count = deriv_count + ?, error = ? WHERE id = ?`,
			status, a.Name(), a.Provider(), n, d, errText, e.id)
		results = append(results, res)
	}
	return results, nil
}

// Extract runs an adapter over a raw file and writes its records. It is
// also what a future `reprocess` uses on files already in raw/.
func Extract(ctx context.Context, v *vault.Vault, l *ledger.Ledger, a adapters.Adapter, exportID int64, provider, path string, progress func(string)) (newItems, seen, derivs int, err error) {
	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()
	insItem, err := tx.Prepare(`INSERT OR IGNORE INTO items(export_id, provider, kind, external_id, ts, ts_end, year, month,
		title, body, people, place, locator, thread_key, alt_key, sensitivity, meta)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, 0, 0, err
	}
	insDeriv, err := tx.Prepare(`INSERT OR IGNORE INTO derivations(export_id, target_key, kind, model, prompt_version, content, confidence, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, 0, 0, err
	}
	now := time.Now().Format(time.RFC3339)
	batch := 0
	commit := func() error {
		insItem.Close()
		insDeriv.Close()
		if err := tx.Commit(); err != nil {
			return err
		}
		if tx, err = l.DB.BeginTx(ctx, nil); err != nil {
			tx = nil
			return err
		}
		if insItem, err = tx.Prepare(`INSERT OR IGNORE INTO items(export_id, provider, kind, external_id, ts, ts_end, year, month,
		title, body, people, place, locator, thread_key, alt_key, sensitivity, meta)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`); err != nil {
			return err
		}
		insDeriv, err = tx.Prepare(`INSERT OR IGNORE INTO derivations(export_id, target_key, kind, model, prompt_version, content, confidence, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
		return err
	}

	err = a.Extract(ctx, path, func(rec adapters.Record) error {
		switch {
		case rec.Item != nil:
			it := rec.Item
			people, _ := json.Marshal(nonNil(it.People))
			meta, _ := json.Marshal(it.Meta)
			if it.Meta == nil {
				meta = []byte("{}")
			}
			// Placeholder dates (1970-01-01 and the like) mean "no date".
			if !it.Time.IsZero() && !adapters.PlausibleTime(it.Time) {
				it.Time = time.Time{}
			}
			if !it.TimeEnd.IsZero() && !adapters.PlausibleTime(it.TimeEnd) {
				it.TimeEnd = time.Time{}
			}
			var year, month any
			ts, tsEnd := "", ""
			if !it.Time.IsZero() {
				ts = it.Time.Format(time.RFC3339)
				year, month = it.Time.Year(), int(it.Time.Month())
			}
			if !it.TimeEnd.IsZero() {
				tsEnd = it.TimeEnd.Format(time.RFC3339)
			}
			prov := provider
			if it.Provider != "" {
				prov = it.Provider
			}
			r, err := insItem.Exec(exportID, prov, it.Kind, it.ExternalID, ts, tsEnd, year, month,
				it.Title, it.Body, string(people), it.Place, it.Locator, it.ThreadKey, it.AltKey, it.Sensitivity, string(meta))
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n > 0 {
				newItems++
			} else {
				seen++
			}
		case rec.Deriv != nil:
			d := rec.Deriv
			r, err := insDeriv.Exec(exportID, d.TargetKey, d.Kind, d.Model, d.PromptVersion, d.Content, d.Confidence, now)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n > 0 {
				derivs++
			}
		}
		batch++
		if batch%5000 == 0 {
			if progress != nil {
				progress(fmt.Sprintf("  %d records (%d new items, %d derivations)", batch, newItems, derivs))
			}
			return commit()
		}
		return nil
	})
	if err != nil && !errors.Is(err, adapters.ErrNoExtractor) {
		return newItems, seen, derivs, err
	}
	insItem.Close()
	insDeriv.Close()
	if cerr := tx.Commit(); cerr != nil {
		return newItems, seen, derivs, cerr
	}
	tx = nil
	return newItems, seen, derivs, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func moveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("refusing to overwrite %s", dst)
	}
	return os.Rename(src, dst)
}

// logError writes the full error to the vault's logs and returns the log path.
func logError(v *vault.Vault, exportID int64, err error) string {
	p := filepath.Join(v.Logs(), fmt.Sprintf("export-%d-%s.log", exportID, time.Now().Format("20060102-150405")))
	_ = os.MkdirAll(v.Logs(), 0o700)
	_ = os.WriteFile(p, []byte(err.Error()+"\n"), 0o600)
	return p
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// HumanSize is exported for the CLI.
func HumanSize(n int64) string { return humanSize(n) }
