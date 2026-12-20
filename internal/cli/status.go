package cli

import (
	"fmt"
	"io"
	"strings"
	"time"
)

func cmdStatus(args []string, out io.Writer) error {
	fs, vp := newFlags("status")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	db := e.l.DB

	fmt.Fprintf(out, "vault   %s\n", e.v.Root)
	n, size := inboxSummary(e)
	if n == 0 {
		fmt.Fprintln(out, "inbox   empty")
	} else {
		fmt.Fprintf(out, "inbox   %d files, %s waiting (`muninn inbox`)\n", n, humanBytes(size))
	}

	var items, derivs int
	db.QueryRow("SELECT count(*) FROM items").Scan(&items)
	db.QueryRow("SELECT count(*) FROM derivations").Scan(&derivs)

	kinds := []string{}
	rows, err := db.Query("SELECT kind, count(*) FROM items GROUP BY kind ORDER BY 2 DESC")
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		var c int
		rows.Scan(&k, &c)
		kinds = append(kinds, fmt.Sprintf("%s %s", num(c), k))
	}
	rows.Close()
	fmt.Fprintf(out, "items   %s", num(items))
	if len(kinds) > 0 {
		fmt.Fprintf(out, " (%s)", strings.Join(kinds, ", "))
	}
	fmt.Fprintln(out)

	// Enrichment: derivations per kind, and how many attach to an item.
	rows, err = db.Query(`SELECT d.kind, d.model, d.prompt_version, count(*),
		  sum(CASE WHEN d.item_id IS NOT NULL
		        OR EXISTS (SELECT 1 FROM items i WHERE i.thread_key = substr(d.target_key, 8))
		        OR EXISTS (SELECT 1 FROM items i WHERE i.alt_key = substr(d.target_key, 8))
		      THEN 1 ELSE 0 END)
		FROM derivations d GROUP BY 1, 2, 3 ORDER BY 4 DESC`)
	if err != nil {
		return err
	}
	first := true
	for rows.Next() {
		var kind, model, pv string
		var c, linked int
		rows.Scan(&kind, &model, &pv, &c, &linked)
		label := "derived"
		if !first {
			label = ""
		}
		first = false
		fmt.Fprintf(out, "%-7s %s %s (%s, %s), %s attached to items\n", label, num(c), kind, model, pv, num(linked))
	}
	rows.Close()
	if first {
		fmt.Fprintln(out, "derived none yet")
	}

	var pending, inBatch, done, parked int
	db.QueryRow(`SELECT coalesce(sum(state = 'pending'), 0), coalesce(sum(state = 'submitted'), 0),
		coalesce(sum(state = 'done'), 0), coalesce(sum(state = 'parked'), 0) FROM work_units`).Scan(&pending, &inBatch, &done, &parked)
	if pending+inBatch+done+parked > 0 {
		fmt.Fprintf(out, "work    %s done, %s in a batch, %s pending", num(done), num(inBatch), num(pending))
		if parked > 0 {
			fmt.Fprintf(out, ", %s parked (`muninn work retry`)", num(parked))
		}
		fmt.Fprintln(out, " (`muninn work status`)")
	}

	var stored, failed int
	db.QueryRow("SELECT count(*) FROM exports WHERE status = 'stored'").Scan(&stored)
	db.QueryRow("SELECT count(*) FROM exports WHERE status IN ('failed', 'extracting')").Scan(&failed)
	if stored > 0 {
		fmt.Fprintf(out, "waiting %d exports kept but not read yet (no extractor)\n", stored)
	}
	if failed > 0 {
		fmt.Fprintf(out, "failed  %d exports (details in %s)\n", failed, e.v.Logs())
	}

	srcs, err := loadSources(e)
	if err != nil {
		return err
	}
	now := time.Now()
	var due []string
	for _, r := range srcs {
		np := nextPull(e, r, now)
		if strings.HasPrefix(np, "DUE") || strings.HasSuffix(np, "LATE") || strings.HasPrefix(np, "requested") {
			due = append(due, fmt.Sprintf("%s: %s", r.Provider, np))
		}
	}
	fmt.Fprintf(out, "sources %d", len(srcs))
	if len(due) > 0 {
		fmt.Fprintf(out, "; attention:\n  %s", strings.Join(due, "\n  "))
	}
	fmt.Fprintln(out)
	return nil
}

func humanBytes(n int64) string {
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
