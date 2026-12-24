package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/baldur/muninn/internal/adapters"
	"github.com/baldur/muninn/internal/vault"
)

// Documents and images: triage, packaging and what happens after.

// planFiles adds a unit for every document and image item that has none.
//
//	document with a text layer     → document-classify (text model)
//	document without one (scanned) → document-scan (vision model, first page as an image; needs pdftoppm for PDFs)
//	image                          → image-describe (fast vision model)
//	records (a slice of a data file) → records-describe (text model)
//	note (Evernote...)             → document-classify
func planFiles(ctx context.Context, tx *sql.Tx, st *PlanStats, dry bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT i.id, i.kind, length(i.body), coalesce(json_extract(i.meta, '$.needs_ocr'), 0),
		coalesce(json_extract(i.meta, '$.format'), '') FROM items i
		WHERE i.kind IN ('document', 'image', 'records', 'note')
		  AND coalesce(json_extract(i.meta, '$.empty'), 0) = 0
		  AND NOT EXISTS (SELECT 1 FROM work_units u WHERE u.unit_key IN ('doc:' || i.id, 'scan:' || i.id, 'img:' || i.id, 'rec:' || i.id))`)
	if err != nil {
		return err
	}
	type cand struct {
		id           int64
		kind, format string
		chars        int
		needsOCR     bool
	}
	var cands []cand
	for rows.Next() {
		var c cand
		var ocr int
		rows.Scan(&c.id, &c.kind, &c.chars, &ocr, &c.format)
		c.needsOCR = ocr != 0
		cands = append(cands, c)
	}
	rows.Close()
	// File units take their recipe's priority; when a recipe's priority
	// changes, queued units follow it. (Email units have per-thread
	// priorities and are left alone.)
	for _, name := range []string{"document-classify", "document-scan", "image-describe", "records-describe"} {
		p := Recipes[name].Priority
		if dry {
			var n int
			tx.QueryRowContext(ctx, `SELECT count(*) FROM work_units WHERE recipe = ? AND state = 'pending' AND priority <> ?`, name, p).Scan(&n)
			st.Reprioritized += n
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE work_units SET priority = ? WHERE recipe = ? AND state = 'pending' AND priority <> ?`, p, name, p)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		st.Reprioritized += int(n)
	}
	_, errPdftoppm := exec.LookPath("pdftoppm")
	now := time.Now().Format(time.RFC3339)
	for _, c := range cands {
		var key, recipe string
		switch {
		case c.kind == "image":
			key, recipe = fmt.Sprintf("img:%d", c.id), "image-describe"
		case c.kind == "note": // Evernote and other notes: read like a text document
			key, recipe = fmt.Sprintf("doc:%d", c.id), "document-classify"
		case c.kind == "records":
			key, recipe = fmt.Sprintf("rec:%d", c.id), "records-describe"
		case !c.needsOCR:
			key, recipe = fmt.Sprintf("doc:%d", c.id), "document-classify"
		case c.format == "pdf" && errPdftoppm != nil:
			st.SkippedNeedsTool++
			continue
		case c.format == "pdf":
			key, recipe = fmt.Sprintf("scan:%d", c.id), "document-scan"
		default:
			st.SkippedNeedsTool++
			continue
		}
		st.ByRecipe[recipe]++
		st.New++
		if dry {
			continue
		}
		ids, _ := json.Marshal([]int64{c.id})
		prof, _ := json.Marshal(map[string]any{"chars": c.chars, "format": c.format, "needs_ocr": c.needsOCR})
		if _, err := tx.ExecContext(ctx, `INSERT INTO work_units(unit_key, recipe, item_ids, n_items, chars, profile, priority, state, updated_at)
			VALUES (?, ?, ?, 1, ?, ?, ?, 'pending', ?)`, key, recipe, string(ids), c.chars, string(prof), Recipes[recipe].Priority, now); err != nil {
			return err
		}
	}
	return nil
}

// renderFile packages a document or image unit. It returns the file
// extension and contents to put in the batch folder.
func (t *Ticker) renderFile(ctx context.Context, u pendingUnit, budget int) (string, []byte, error) {
	if len(u.ItemIDs) != 1 {
		return "", nil, fmt.Errorf("unit %d: want one item", u.ID)
	}
	var title, body, rawPath, format, locator string
	var part, nrec int
	err := t.L.DB.QueryRowContext(ctx, `SELECT i.title, i.body, e.raw_path, coalesce(json_extract(i.meta, '$.format'), ''), i.locator,
		coalesce(json_extract(i.meta, '$.part'), 0), coalesce(json_extract(i.meta, '$.records'), 0)
		FROM items i JOIN exports e ON e.id = i.export_id WHERE i.id = ?`, u.ItemIDs[0]).Scan(&title, &body, &rawPath, &format, &locator, &part, &nrec)
	if err != nil {
		return "", nil, err
	}
	raw, _ := t.V.RawFile(rawPath)
	switch {
	case strings.HasPrefix(u.Key, "doc:"):
		header := fmt.Sprintf("Document file: %s\nFormat: %s, %d characters of text\n\n", title, format, len(body))
		return ".txt", []byte(headTail(header, body, budget)), nil
	case strings.HasPrefix(u.Key, "rec:"):
		header := fmt.Sprintf("Data file slice: %s\nSlice %d of the file, %d records, one per line\n\n", title, part, nrec)
		return ".txt", []byte(headTail(header, body, budget)), nil
	case strings.HasPrefix(u.Key, "img:"):
		p, done, err := adapters.Materialize(raw, locator)
		if err != nil {
			return "", nil, err
		}
		defer done()
		b, err := os.ReadFile(p)
		return strings.ToLower(filepath.Ext(adapters.LocatedName(raw, locator))), b, err
	case strings.HasPrefix(u.Key, "scan:"):
		p, done, err := adapters.Materialize(raw, locator)
		if err != nil {
			return "", nil, err
		}
		defer done()
		b, err := firstPagePNG(ctx, p)
		return ".png", b, err
	}
	return "", nil, fmt.Errorf("unit %d: unknown kind %q", u.ID, u.Key)
}

// headTail keeps the start and the end of a long text: most documents say
// what they are at the top and sum up at the bottom.
func headTail(header, body string, budget int) string {
	avail := budget - len(header) - 64
	if len(body) <= avail {
		return header + body
	}
	head := avail * 7 / 10
	tail := avail - head
	return header + cutAtRune(body, head) + "\n[… middle of the document left out …]\n" + body[len(body)-tailStart(body, tail):]
}

func tailStart(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	i := len(s) - n
	for i < len(s) && (s[i]&0xC0) == 0x80 {
		i++
	}
	return len(s) - i
}

func firstPagePNG(ctx context.Context, pdf string) ([]byte, error) {
	bin, err := exec.LookPath("pdftoppm")
	if err != nil {
		return nil, errors.New("pdftoppm not installed (brew install poppler)")
	}
	dir, err := os.MkdirTemp("", "muninn-scan-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	prefix := filepath.Join(dir, "page")
	if err := exec.CommandContext(ctx, bin, "-png", "-r", "110", "-f", "1", "-l", "1", "-singlefile", pdf, prefix).Run(); err != nil {
		return nil, errors.New("pdftoppm could not render the first page")
	}
	f, err := os.Open(prefix + ".png")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// afterCollect acts on a finished derivation:
//   - a document's own date fills in the item's date when it had none, so it shows in coverage and the timeline
//   - its sensitivity is recorded on the item
//   - financial documents are copied into fin's inbox (never moved; once per item)
//
// It returns a content-free note of what it did.
func afterCollect(ctx context.Context, tx *sql.Tx, v *vault.Vault, recipe string, unitKey string, fields map[string]any) (handed bool, err error) {
	if recipe != "document-classify" && recipe != "document-scan" && recipe != "records-describe" {
		return false, nil
	}
	var itemID int64
	if _, err := fmt.Sscanf(unitKey[strings.Index(unitKey, ":")+1:], "%d", &itemID); err != nil {
		return false, nil
	}
	str := func(k string) string { s, _ := fields[k].(string); return strings.TrimSpace(s) }
	if d, err := time.Parse("2006-01-02", str("date")); err == nil && d.Year() > 1900 && d.Before(time.Now().AddDate(1, 0, 0)) {
		tx.ExecContext(ctx, `UPDATE items SET ts = ?, year = ?, month = ? WHERE id = ? AND ts = ''`,
			d.Format(time.RFC3339), d.Year(), int(d.Month()), itemID)
	}
	if d, err := time.Parse("2006-01-02", str("date_end")); err == nil && d.Year() > 1900 && d.Before(time.Now().AddDate(1, 0, 0)) {
		tx.ExecContext(ctx, `UPDATE items SET ts_end = ? WHERE id = ? AND ts_end = '' AND ts <= ?`,
			d.Format(time.RFC3339), itemID, d.Format(time.RFC3339))
	}
	if s := str("sensitivity"); s != "" && s != "none" {
		tx.ExecContext(ctx, `UPDATE items SET sensitivity = ? WHERE id = ? AND sensitivity = ''`, s, itemID)
	}
	if recipe == "records-describe" {
		return false, nil // data files are never handed to fin
	}
	switch str("doc_type") {
	case "statement", "payslip", "receipt", "invoice", "bill", "tax":
	default:
		return false, nil
	}
	if str("finance") != "yes" {
		return false, nil
	}
	return handOffToFin(ctx, tx, v, itemID)
}

// FinInbox is fin's inbox folder, or "" unless the vault's config names
// fin_home explicitly and that folder has an inbox. There is deliberately
// no default and no environment fallback: copying files into another
// tool's inbox must be something the person switched on for this vault.
func FinInbox(v *vault.Vault) string {
	home := v.Config.FinHome
	if home == "" {
		return ""
	}
	if strings.HasPrefix(home, "~/") {
		h, _ := os.UserHomeDir()
		home = filepath.Join(h, home[2:])
	}
	inbox := filepath.Join(home, "inbox")
	if st, err := os.Stat(inbox); err != nil || !st.IsDir() {
		return ""
	}
	return inbox
}

func handOffToFin(ctx context.Context, tx *sql.Tx, v *vault.Vault, itemID int64) (bool, error) {
	if !v.Config.FinHandoff {
		return false, nil
	}
	inbox := FinInbox(v)
	if inbox == "" {
		return false, nil
	}
	var n int
	tx.QueryRowContext(ctx, `SELECT count(*) FROM handoffs WHERE item_id = ? AND target = 'fin'`, itemID).Scan(&n)
	if n > 0 {
		return false, nil
	}
	var rawPath, sha, locator, kind string
	if err := tx.QueryRowContext(ctx, `SELECT e.raw_path, e.sha256, i.locator, i.kind FROM items i JOIN exports e ON e.id = i.export_id WHERE i.id = ?`,
		itemID).Scan(&rawPath, &sha, &locator, &kind); err != nil {
		return false, err
	}
	if kind != "document" || strings.Contains(locator, "#") {
		return false, nil // only whole files: a note or a slice would hand over the file it sits in
	}
	raw, _ := v.RawFile(rawPath)
	src, done, err := adapters.Materialize(raw, locator) // the document itself, also when it sits inside a zip
	if err != nil {
		return false, err
	}
	defer done()
	name := adapters.LocatedName(raw, locator)
	dst := filepath.Join(inbox, name)
	if _, err := os.Stat(dst); err == nil {
		dst = filepath.Join(inbox, sha[:8]+"-"+name)
	}
	if err := copyFile(src, dst); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO handoffs(item_id, target, path, at) VALUES (?, 'fin', ?, ?)`, itemID, dst, time.Now().Format(time.RFC3339))
	return err == nil, err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	return out.Close()
}

// tidyFields fixes, in code, what a model gets wrong often and a rule can
// settle for certain: the user is never one of their own "people", and a
// date_end that repeats date says nothing.
func tidyFields(recipe string, fields map[string]any, o ownerID) {
	if s, ok := fields["people"].(string); ok && s != "" {
		var keep []string
		for _, p := range strings.Split(s, ";") {
			p = strings.TrimSpace(p)
			if p == "" || o.is(p) {
				continue
			}
			keep = append(keep, p)
		}
		fields["people"] = strings.Join(keep, "; ")
	}
	if d, _ := fields["date"].(string); d != "" {
		if e, _ := fields["date_end"].(string); strings.TrimSpace(e) == strings.TrimSpace(d) {
			fields["date_end"] = ""
		}
	}
}
