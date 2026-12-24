package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/baldur/muninn/internal/ledger"
)

type PlanOptions struct {
	OwnerEmails       []string
	OwnerName         string
	Budget            int  // per-item character limit for the model (MachineFriends' max_item_chars, less a margin)
	IncludeSummarized bool // also plan threads that already have a summary (e.g. from the pilot)
	DryRun            bool
}

// PlanStats counts what triage found. Content-free.
type PlanStats struct {
	Threads           int
	SkippedSpamTrash  int
	SkippedSummarized int
	Withdrawn         int // queued units of threads now skipped (summarized since, or spam/trash only), taken back out
	SkippedNeedsTool  int // scanned documents waiting for a tool (pdftoppm)
	Reprioritized     int // queued units moved to their current priority
	New, Updated      int
	Unchanged         int
	ByRecipe          map[string]int // units by recipe, new + updated + unchanged
	OwnerKnown        bool
}

const DefaultBudget = 7600 // MachineFriends' max_item_chars (8000) less room for its own framing

// Plan triages every email into work units and routes each to a recipe.
// It is incremental: units whose items haven't changed are left alone, and
// a thread that grew (a newer export) goes back to pending.
func Plan(ctx context.Context, l *ledger.Ledger, opt PlanOptions) (PlanStats, error) {
	if opt.Budget <= 0 {
		opt.Budget = DefaultBudget
	}
	st := PlanStats{ByRecipe: map[string]int{}, OwnerKnown: len(opt.OwnerEmails) > 0}
	me := newOwner(opt.OwnerName, opt.OwnerEmails)

	summarized := map[string]bool{}
	if !opt.IncludeSummarized {
		rows, err := l.DB.QueryContext(ctx, `SELECT target_key FROM derivations WHERE kind = 'summary' AND target_key LIKE 'thread:%'`)
		if err != nil {
			return st, err
		}
		for rows.Next() {
			var k string
			rows.Scan(&k)
			k = strings.TrimPrefix(k, "thread:")
			if i := strings.Index(k, "#"); i >= 0 {
				continue // a part summary doesn't cover the whole thread
			}
			summarized[k] = true
		}
		rows.Close()
	}

	var maxID int64
	threads := map[string][]emailInfo{}
	var order []string
	rows, err := l.DB.QueryContext(ctx, `SELECT id, thread_key, alt_key, ts, coalesce(year, 0), coalesce(month, 0),
		coalesce(json_extract(meta, '$.from'), ''), coalesce(json_extract(meta, '$.labels'), '[]'), body
		FROM items WHERE kind = 'email' ORDER BY id`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var it emailInfo
		var ts, from, labels, body string
		if err := rows.Scan(&it.ID, &it.Thread, &it.Alt, &ts, &it.Year, &it.Month, &from, &labels, &body); err != nil {
			rows.Close()
			return st, err
		}
		maxID = max(maxID, it.ID)
		it.Time, _ = time.Parse(time.RFC3339, ts)
		it.From = AddrOf(from)
		it.Owner = me.is(from)
		it.Automated = !it.Owner && IsAutomated(it.From)
		it.Chars = len(StripQuotes(body))
		it.SpamTrash = strings.Contains(labels, `"Spam"`) || strings.Contains(labels, `"Trash"`)
		if it.Thread == "" {
			it.Thread = "item:" + itoa(int(it.ID))
		}
		if _, ok := threads[it.Thread]; !ok {
			order = append(order, it.Thread)
		}
		threads[it.Thread] = append(threads[it.Thread], it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}

	tx, err := l.DB.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer tx.Rollback()
	now := time.Now().Format(time.RFC3339)
	for _, key := range order {
		items := threads[key]
		st.Threads++
		allJunk := true
		for _, it := range items {
			if !it.SpamTrash {
				allJunk = false
				break
			}
		}
		skip := false
		switch {
		case allJunk:
			st.SkippedSpamTrash++
			skip = true
		case summarized[key] || anyAltSummarized(items, summarized):
			st.SkippedSummarized++
			skip = true
		}
		if skip {
			// A unit queued before the thread's summary arrived (the pilot's
			// summaries ingested after the mail, say) would redo that work.
			n, err := withdrawThread(ctx, tx, key, opt.DryRun)
			if err != nil {
				return st, err
			}
			st.Withdrawn += n
			continue
		}
		for _, part := range splitThread(key, items, opt.Budget) {
			pr := profileEmail(part, st.OwnerKnown)
			recipe, score := routeEmail(pr, opt.Budget)
			prio := UnitPriority(recipe, score)
			ids := make([]int64, len(part.Items))
			for i, it := range part.Items {
				ids[i] = it.ID
			}
			idsJSON, _ := json.Marshal(ids)
			profJSON, _ := json.Marshal(pr)
			st.ByRecipe[recipe]++

			var id int64
			var n, oldPrio int
			var state string
			err := tx.QueryRowContext(ctx, `SELECT id, n_items, state, priority FROM work_units WHERE unit_key = ?`, part.Key).Scan(&id, &n, &state, &oldPrio)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				st.New++
				if !opt.DryRun {
					if _, err := tx.ExecContext(ctx, `INSERT INTO work_units(unit_key, recipe, item_ids, n_items, chars, profile, priority, state, updated_at)
						VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', ?)`, part.Key, recipe, string(idsJSON), len(ids), pr.Chars, string(profJSON), prio, now); err != nil {
						return st, err
					}
				}
			case err != nil:
				return st, err
			case n != len(ids) && state != "submitted":
				st.Updated++
				if !opt.DryRun {
					if _, err := tx.ExecContext(ctx, `UPDATE work_units SET recipe = ?, item_ids = ?, n_items = ?, chars = ?, profile = ?, priority = ?,
						state = 'pending', attempts = 0, updated_at = ? WHERE id = ?`, recipe, string(idsJSON), len(ids), pr.Chars, string(profJSON), prio, now, id); err != nil {
						return st, err
					}
				}
			default:
				st.Unchanged++
				if state == "pending" && oldPrio != prio {
					// queued under an older priority scheme: follow the current one
					st.Reprioritized++
					if !opt.DryRun {
						if _, err := tx.ExecContext(ctx, `UPDATE work_units SET priority = ? WHERE id = ?`, prio, id); err != nil {
							return st, err
						}
					}
				}
			}
		}
	}
	if err := planFiles(ctx, tx, &st, opt.DryRun); err != nil {
		return st, err
	}
	if !opt.DryRun {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO kv(k, v) VALUES ('planned_max_item', ?)`, itoa(int(maxID))); err != nil {
			return st, err
		}
	}
	return st, tx.Commit()
}

// withdrawThread removes a thread's units that are queued and never tried.
// Units in a batch or done are left alone.
func withdrawThread(ctx context.Context, tx *sql.Tx, key string, dry bool) (int, error) {
	// Parts are "thread:<key>#<label>": everything between "#" and "$" (the
	// next byte) as a range, so the unit_key index does the work.
	whole, lo, hi := "thread:"+key, "thread:"+key+"#", "thread:"+key+"$"
	// The unary + keeps SQLite on the unit_key index rather than the state index (every pending unit).
	where := `+state = 'pending' AND +attempts = 0 AND (unit_key = ? OR (unit_key > ? AND unit_key < ?))`
	if dry {
		var n int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM work_units WHERE `+where, whole, lo, hi).Scan(&n)
		return n, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM work_units WHERE `+where, whole, lo, hi)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func anyAltSummarized(items []emailInfo, summarized map[string]bool) bool {
	for _, it := range items {
		if it.Alt != "" && summarized[it.Alt] {
			return true
		}
	}
	return false
}

// NeedsPlan reports whether items arrived since the last plan.
func NeedsPlan(ctx context.Context, l *ledger.Ledger) (bool, error) {
	var maxID int64
	if err := l.DB.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM items`).Scan(&maxID); err != nil {
		return false, err
	}
	var v string
	err := l.DB.QueryRowContext(ctx, `SELECT v FROM kv WHERE k = 'planned_max_item'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return maxID > 0, nil
	}
	if err != nil {
		return false, err
	}
	return v != itoa(int(maxID)), nil
}
