package work

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/baldur/muninn/internal/ledger"
	"github.com/baldur/muninn/internal/vault"
)

// MaxAttempts: a unit that fails this many times is parked for the person.
const MaxAttempts = 3

// InFlight is how many batches muninn keeps at MachineFriends at once (with
// worker.local_parallel at 2, two run while the third waits), so
// the Mac has the next batch queued while one runs, and still has work
// if the chore is made to wait.
const InFlight = 3

// Report is what a tick tells MachineFriends ($MF_REPORT) and the terminal.
// Content-free by construction: counts, ids and recipe names.
type Report struct {
	Verdict    string  `json:"verdict"`
	Confidence float64 `json:"confidence"`
	Summary    string  `json:"summary"`
	Remaining  int     `json:"remaining"`
	Done       int     `json:"done"`
	Unit       string  `json:"unit"`
	Next       string  `json:"next,omitempty"`
	Progress   *bool   `json:"progress,omitempty"`
}

type Ticker struct {
	V      *vault.Vault
	L      *ledger.Ledger
	MF     MF
	Models map[string]string // recipe → model name override (from config)
	Skip   []string          // recipes never submitted (from config); their units wait
	Turns  []string          // recipes that take turns, batch by batch (from config)
	// RequireManifest: with MachineFriends, refuse to submit unless the
	// vault's .machinefriends.json says "cloud": "never".
	RequireManifest bool
	Now             func() time.Time
	Depth           int // batches kept at MachineFriends at once; 0 means InFlight
}

// ManifestOK checks that the vault is a MachineFriends project that never
// uses the cloud. Without it muninn refuses to submit anything.
func ManifestOK(v *vault.Vault) error {
	b, err := os.ReadFile(v.Path(".machinefriends.json"))
	if err != nil {
		return errors.New("vault has no .machinefriends.json: run `muninn work install`")
	}
	var m struct {
		Cloud string `json:"cloud"`
	}
	if json.Unmarshal(b, &m) != nil || m.Cloud != "never" {
		return errors.New(`vault .machinefriends.json must say "cloud": "never"`)
	}
	return nil
}

// Tick does one step: collect a finished batch, plan if new items arrived,
// submit the next batch. It never waits for a batch to finish.
func (t *Ticker) Tick(ctx context.Context) (Report, error) {
	no := false
	if t.RequireManifest {
		if err := ManifestOK(t.V); err != nil {
			return Report{Verdict: "rejected", Summary: err.Error(), Progress: &no}, err
		}
	}
	caps, err := t.MF.Capabilities(ctx)
	if err == nil {
		err = CheckCaps(caps)
	}
	if err != nil {
		return Report{Verdict: "uncertain", Confidence: 0.3, Summary: err.Error(), Progress: &no}, err
	}

	var notes []string
	if c, _, err := t.CollectTrials(ctx); err == nil && c > 0 {
		notes = append(notes, fmt.Sprintf("collected %d trial tasks", c))
	}
	// 1. Collect every finished batch; note the oldest still running.
	type sub struct {
		id   int64
		task string
	}
	var subs []sub
	rows, err := t.L.DB.QueryContext(ctx, `SELECT id, task_id FROM work_batches WHERE state = 'submitted' ORDER BY id`)
	if err != nil {
		return Report{}, err
	}
	for rows.Next() {
		var b sub
		rows.Scan(&b.id, &b.task)
		subs = append(subs, b)
	}
	rows.Close()
	var waitOn string
	inFlight, collected := 0, 0
	for _, b := range subs {
		task, err := t.MF.Show(ctx, b.task)
		if err != nil {
			return t.report("uncertain", "could not read batch "+b.task+": "+err.Error(), "", false), err
		}
		if !task.Terminal() {
			inFlight++
			if waitOn == "" {
				waitOn = b.task
			}
			continue
		}
		ok, redo, handed, err := t.collect(ctx, b.id, task)
		if err != nil {
			return t.report("uncertain", "collecting batch "+b.task+": "+err.Error(), "", false), err
		}
		collected++
		note := fmt.Sprintf("batch %d %s: %d done, %d to redo", b.id, verdictOr(task), ok, redo)
		if handed > 0 {
			note += fmt.Sprintf(", %d documents handed to fin", handed)
		}
		notes = append(notes, note)
	}

	// 2. Plan new items.
	if need, err := NeedsPlan(ctx, t.L); err != nil {
		return Report{}, err
	} else if need {
		budget := DefaultBudget
		if caps.Limits.MaxItemChars > 0 {
			budget = caps.Limits.MaxItemChars - 400
		}
		st, err := Plan(ctx, t.L, PlanOptions{OwnerEmails: t.V.Config.OwnerEmails, OwnerName: t.V.Config.OwnerName, Budget: budget})
		if err != nil {
			return Report{}, err
		}
		notes = append(notes, fmt.Sprintf("planned %d new and %d grown units", st.New, st.Updated))
	}

	// 3. Top up to InFlight batches.
	depth := t.Depth
	if depth <= 0 {
		depth = InFlight
	}
	submitted := 0
	for inFlight < depth {
		next, summary, err := t.submitNext(ctx, caps)
		if err != nil {
			notes = append(notes, err.Error())
			if submitted == 0 && waitOn == "" {
				return t.report("uncertain", strings.Join(notes, "; "), "", false), err
			}
			break
		}
		if next == "" {
			break
		}
		notes = append(notes, summary)
		inFlight++
		submitted++
		if waitOn == "" {
			waitOn = next
		}
	}
	if len(notes) == 0 {
		if waitOn != "" {
			notes = append(notes, fmt.Sprintf("%d batches running", inFlight))
		} else {
			notes = append(notes, "nothing to do")
		}
	}
	// The next tick starts when the oldest running batch ends.
	return t.report("accepted", strings.Join(notes, "; "), waitOn, waitOn != "" || collected > 0), nil
}

func verdictOr(t *Task) string {
	if t.Verdict != "" {
		return t.Verdict
	}
	return t.State
}

func (t *Ticker) report(verdict, summary, next string, progress bool) Report {
	r := Report{Verdict: verdict, Confidence: 0.9, Summary: summary, Unit: "attempts", Next: next}
	if verdict != "accepted" {
		r.Confidence = 0.4
	}
	if !progress {
		f := false
		r.Progress = &f
	}
	not, args := t.notSkipped()
	// Work left is counted in attempts, not units: a rejected batch still
	// uses up an attempt of each unit it carried (they are parked after
	// MaxAttempts), so it shows as progress and MachineFriends doesn't
	// read a run of rejections as a stuck chore and make it wait.
	t.L.DB.QueryRow(`SELECT coalesce(sum(max(?, 1) - attempts), 0) FROM work_units WHERE state IN ('pending', 'submitted')`+not,
		append([]any{MaxAttempts}, args...)...).Scan(&r.Remaining)
	t.L.DB.QueryRow(`SELECT count(*) FROM work_units WHERE state = 'done'`).Scan(&r.Done)
	return r
}

// notSkipped is a condition (with its arguments) that leaves out the
// skipped recipes' units.
func (t *Ticker) notSkipped() (string, []any) {
	if len(t.Skip) == 0 {
		return "", nil
	}
	args := make([]any, len(t.Skip))
	for i, s := range t.Skip {
		args[i] = s
	}
	return " AND recipe NOT IN (?" + strings.Repeat(", ?", len(t.Skip)-1) + ")", args
}

// turn: when the picked recipe is one of those that take turns, the one of
// them (with units of the same kind pending: first attempts or retries)
// whose last batch of that kind is the oldest, or that never had one, goes
// instead. Recipes not on the list keep the priority order.
func (t *Ticker) turn(ctx context.Context, picked string, retry bool) string {
	if !slices.Contains(t.Turns, picked) {
		return picked
	}
	kind, batchKind := "attempts = 0", "rigor <> 'thorough'"
	if retry {
		kind, batchKind = "attempts > 0", "rigor = 'thorough'"
	}
	best, bestLast := picked, int64(1<<62)
	for _, name := range t.Turns {
		if slices.Contains(t.Skip, name) {
			continue
		}
		var has int
		t.L.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM work_units WHERE state = 'pending' AND recipe = ? AND `+kind+`)`, name).Scan(&has)
		if has == 0 {
			continue
		}
		var last sql.NullInt64
		t.L.DB.QueryRowContext(ctx, `SELECT max(id) FROM work_batches WHERE recipe = ? AND `+batchKind, name).Scan(&last)
		at := last.Int64 // 0: never had a batch, so it goes first
		if at < bestLast {
			best, bestLast = name, at
		}
	}
	return best
}

// lastWasRetry: the latest batch submitted was a retry (retries are the
// only batches sent "thorough"; no recipe's own rigor is).
func (t *Ticker) lastWasRetry(ctx context.Context) bool {
	var rigor string
	t.L.DB.QueryRowContext(ctx, `SELECT rigor FROM work_batches ORDER BY id DESC LIMIT 1`).Scan(&rigor)
	return rigor == "thorough"
}

type pendingUnit struct {
	ID       int64
	Key      string
	Recipe   string
	ItemIDs  []int64
	Attempts int
}

// submitNext picks the highest-priority pending unit, gathers a batch of
// units like it (same recipe; first attempts and retries kept apart, since
// retries get a stricter check), packages and submits them.
func (t *Ticker) submitNext(ctx context.Context, caps *Caps) (taskID, summary string, err error) {
	var recipeName string
	var retry bool
	not, args := t.notSkipped()
	err = t.L.DB.QueryRowContext(ctx, `SELECT recipe, attempts > 0 FROM work_units WHERE state = 'pending'`+not+`
		ORDER BY priority DESC, id LIMIT 1`, args...).Scan(&recipeName, &retry)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	// Retries and first attempts take turns: after a retry batch, first
	// attempts go next when there are any. Retries are the hard units and
	// are often rejected again, and MachineFriends backs off a chore whose
	// batches fail in a row, so a run of them would stall everything else.
	if retry && t.lastWasRetry(ctx) {
		var fresh string
		if t.L.DB.QueryRowContext(ctx, `SELECT recipe FROM work_units WHERE state = 'pending' AND attempts = 0`+not+`
			ORDER BY priority DESC, id LIMIT 1`, args...).Scan(&fresh) == nil {
			recipeName, retry = fresh, false
		}
	}
	recipeName = t.turn(ctx, recipeName, retry)
	r, ok := Recipes[recipeName]
	if !ok {
		return "", "", fmt.Errorf("unknown recipe %q", recipeName)
	}
	override, _ := ModelFor(ctx, t.L, t.Models, r.Name)
	model, err := PickModel(caps, r, override)
	if err != nil {
		return "", "", err
	}
	budget := DefaultBudget
	if caps.Limits.MaxItemChars > 0 {
		budget = caps.Limits.MaxItemChars - 400
	}
	rigor := r.Rigor
	size := r.BatchSize
	cond := "attempts = 0"
	if retry {
		rigor, size, cond = "thorough", max(r.BatchSize/3, 1), "attempts > 0"
	}
	rows, err := t.L.DB.QueryContext(ctx, `SELECT id, unit_key, item_ids, attempts FROM work_units
		WHERE state = 'pending' AND recipe = ? AND `+cond+` ORDER BY priority DESC, id LIMIT ?`, recipeName, size)
	if err != nil {
		return "", "", err
	}
	var units []pendingUnit
	for rows.Next() {
		var u pendingUnit
		var ids string
		rows.Scan(&u.ID, &u.Key, &ids, &u.Attempts)
		json.Unmarshal([]byte(ids), &u.ItemIDs)
		u.Recipe = recipeName
		units = append(units, u)
	}
	rows.Close()

	now := t.now()
	res, err := t.L.DB.ExecContext(ctx, `INSERT INTO work_batches(recipe, model, rigor, n_units, dir, submitted_at, state)
		VALUES (?, ?, ?, ?, '', ?, 'submitted')`, recipeName, model.Name, rigor, len(units), now.Format(time.RFC3339))
	if err != nil {
		return "", "", err
	}
	batchID, _ := res.LastInsertId()
	relDir := filepath.Join("work", "batches", fmt.Sprintf("%06d", batchID))
	dir := t.V.Path(relDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	var skipped []int64
	written := 0
	for _, u := range units {
		ext, data, err := t.render(ctx, u, budget)
		if err != nil {
			// One unrenderable unit (a missing raw file, a tool failing) must not stall the queue.
			skipped = append(skipped, u.ID)
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("u%d%s", u.ID, ext)), data, 0o600); err != nil {
			return "", "", err
		}
		written++
	}
	for _, id := range skipped {
		t.L.DB.ExecContext(ctx, `UPDATE work_units SET attempts = attempts + 1,
			state = CASE WHEN attempts + 1 >= ? THEN 'parked' ELSE 'pending' END WHERE id = ?`, MaxAttempts, id)
	}
	if written == 0 {
		os.RemoveAll(dir)
		t.L.DB.ExecContext(ctx, `DELETE FROM work_batches WHERE id = ?`, batchID)
		return "", fmt.Sprintf("%d units could not be packaged; they'll be retried, then parked", len(skipped)), nil
	}
	units = keepUnits(units, skipped)
	title := fmt.Sprintf("muninn %s ×%d (batch %d)", r.PromptVersion(), len(units), batchID)
	if retry {
		title += " retry"
	}
	taskID, err = t.MF.Submit(ctx, SubmitRequest{
		Project: t.V.Root, InputDir: dir, Schema: r.SchemaJSON(), Rigor: rigor,
		Model: model.Name, Title: title, Goal: r.Goal, Priority: 0,
	})
	if err != nil {
		t.L.DB.ExecContext(ctx, `UPDATE work_batches SET state = 'failed', finished_at = ? WHERE id = ?`, now.Format(time.RFC3339), batchID)
		os.RemoveAll(dir)
		return "", "", err
	}
	tx, err := t.L.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	tx.ExecContext(ctx, `UPDATE work_batches SET task_id = ?, dir = ?, n_units = ? WHERE id = ?`, taskID, relDir, len(units), batchID)
	for _, u := range units {
		tx.ExecContext(ctx, `UPDATE work_units SET state = 'submitted', batch_id = ?, updated_at = ? WHERE id = ?`, batchID, now.Format(time.RFC3339), u.ID)
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return taskID, fmt.Sprintf("submitted batch %d: %d %s units to %s (%s)", batchID, len(units), recipeName, model.Name, rigor), nil
}

func keepUnits(units []pendingUnit, drop []int64) []pendingUnit {
	if len(drop) == 0 {
		return units
	}
	skip := map[int64]bool{}
	for _, id := range drop {
		skip[id] = true
	}
	var out []pendingUnit
	for _, u := range units {
		if !skip[u.ID] {
			out = append(out, u)
		}
	}
	return out
}

// render packages one unit as the file a model sees: email threads as text,
// documents as text, images and scans as images.
func (t *Ticker) render(ctx context.Context, u pendingUnit, budget int) (string, []byte, error) {
	if strings.HasPrefix(u.Key, "thread:") {
		text, err := t.renderUnit(ctx, u, budget)
		return ".txt", []byte(text), err
	}
	return t.renderFile(ctx, u, budget)
}

// renderUnit writes the self-contained text a model sees for one email thread.
func (t *Ticker) renderUnit(ctx context.Context, u pendingUnit, budget int) (string, error) {
	if len(u.ItemIDs) == 0 {
		return "", fmt.Errorf("unit %d has no items", u.ID)
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(u.ItemIDs)), ",")
	args := make([]any, len(u.ItemIDs))
	for i, id := range u.ItemIDs {
		args[i] = id
	}
	rows, err := t.L.DB.QueryContext(ctx, `SELECT title, ts, coalesce(json_extract(meta, '$.from'), ''), people, body,
		coalesce(json_extract(meta, '$.attachments'), '[]') FROM items WHERE id IN (`+ph+`) ORDER BY ts, id`, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var msgs []renderedMessage
	me := newOwner(t.V.Config.OwnerName, t.V.Config.OwnerEmails)
	people := map[string]bool{}
	var plist []string
	var first, last, subject string
	for rows.Next() {
		var title, ts, from, ppl, body, atts string
		if err := rows.Scan(&title, &ts, &from, &ppl, &body, &atts); err != nil {
			return "", err
		}
		date := ts
		if len(date) >= 16 {
			date = strings.Replace(date[:16], "T", " ", 1)
		}
		if first == "" {
			first, subject = date, title
		}
		last = date
		var al []struct {
			Name string `json:"name"`
		}
		json.Unmarshal([]byte(atts), &al)
		if me.is(from) {
			from = "the user"
		}
		m := renderedMessage{Date: date, From: from, Body: StripQuotes(body)}
		for _, a := range al {
			m.Attachments = append(m.Attachments, a.Name)
		}
		if title != subject {
			m.Subject = title
		}
		for _, p := range peopleList(ppl) {
			if me.is(p) {
				continue // the user is never one of "the people"
			}
			if !people[p] && len(plist) < 15 {
				people[p] = true
				plist = append(plist, p)
			}
		}
		msgs = append(msgs, m)
	}
	var h strings.Builder
	fmt.Fprintf(&h, "Email thread: %s\n", subject)
	if i := strings.Index(u.Key, "#"); i >= 0 {
		fmt.Fprintf(&h, "Part: only the messages from %s of a longer thread\n", u.Key[i+1:])
	}
	fmt.Fprintf(&h, "Dates: %s to %s\nMessages: %d\nOther people: %s\n", first, last, len(msgs), strings.Join(plist, "; "))
	if me.known() {
		h.WriteString("Messages from the user are marked \"From: the user\".")
		if len(t.V.Config.OwnerEmails) > 0 {
			fmt.Fprintf(&h, " The user's own addresses (%s, also with a +tag) never go in people.", strings.Join(t.V.Config.OwnerEmails, ", "))
		}
		h.WriteString("\n")
	}
	if n := strings.TrimSpace(t.V.Config.OwnerName); n != "" {
		fmt.Fprintf(&h, "The user's name is %s, also when written surname first, with a middle name or initial, or at any "+
			"other address: that is the user, never one of the people.\n", n)
	}
	h.WriteString("\n")
	text, _ := packThread(h.String(), msgs, budget)
	return text, rows.Err()
}

// collect reads a finished batch. Items MachineFriends judged ok (or, in
// an accepted batch, didn't sample) become derivations; the rest go back
// to pending with one more attempt, and are parked after MaxAttempts.
func (t *Ticker) collect(ctx context.Context, batchID int64, task *Task) (ok, redo, handed int, err error) {
	var recipeName, relDir string
	if err := t.L.DB.QueryRowContext(ctx, `SELECT recipe, dir FROM work_batches WHERE id = ?`, batchID).Scan(&recipeName, &relDir); err != nil {
		return 0, 0, 0, err
	}
	r := Recipes[recipeName]
	results := map[int64]map[string]string{}
	for _, a := range task.Artifacts {
		if strings.HasSuffix(a, "results.jsonl") {
			results, err = readResults(a)
			if err != nil {
				return 0, 0, 0, err
			}
		}
	}
	rows, err := t.L.DB.QueryContext(ctx, `SELECT id, unit_key FROM work_units WHERE batch_id = ? AND state = 'submitted'`, batchID)
	if err != nil {
		return 0, 0, 0, err
	}
	type unit struct {
		id  int64
		key string
	}
	var units []unit
	for rows.Next() {
		var u unit
		rows.Scan(&u.id, &u.key)
		units = append(units, u)
	}
	rows.Close()

	now := t.now().Format(time.RFC3339)
	tx, err := t.L.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()
	for _, u := range units {
		row, has := results[u.id]
		good := has && row["_error"] == "" &&
			(row["_check"] == "ok" || (row["_check"] == "" && task.Verdict == "accepted"))
		if good {
			model := row["_model"]
			fields := map[string]any{}
			for k, v := range row {
				if k != "item" && !strings.HasPrefix(k, "_") {
					fields[k] = v
				}
			}
			tidyFields(recipeName, fields, newOwner(t.V.Config.OwnerName, t.V.Config.OwnerEmails))
			fields["_mf_task"] = task.ID
			fields["_check"] = row["_check"]
			content, _ := json.Marshal(fields)
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO derivations(target_key, kind, model, prompt_version, content, confidence, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, u.key, r.Kind, model, r.PromptVersion(), string(content), task.Confidence, now); err != nil {
				return ok, redo, handed, err
			}
			if h, err := afterCollect(ctx, tx, t.V, recipeName, u.key, fields); err == nil && h {
				handed++
			}
			tx.ExecContext(ctx, `UPDATE work_units SET state = 'done', updated_at = ? WHERE id = ?`, now, u.id)
			ok++
			continue
		}
		redo++
		tx.ExecContext(ctx, `UPDATE work_units SET attempts = attempts + 1,
			state = CASE WHEN attempts + 1 >= ? THEN 'parked' ELSE 'pending' END, batch_id = NULL, updated_at = ? WHERE id = ?`,
			MaxAttempts, now, u.id)
	}
	tx.ExecContext(ctx, `UPDATE work_batches SET state = 'collected', finished_at = ?, verdict = ?, confidence = ?, n_ok = ?, n_redo = ? WHERE id = ?`,
		now, verdictOr(task), task.Confidence, ok, redo, batchID)
	if err := tx.Commit(); err != nil {
		return ok, redo, handed, err
	}
	if relDir != "" {
		os.RemoveAll(t.V.Path(relDir)) // MachineFriends keeps its own copy of the inputs
	}
	return ok, redo, handed, nil
}

func readResults(path string) (map[int64]map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[int64]map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var raw map[string]any
		if json.Unmarshal(sc.Bytes(), &raw) != nil {
			continue
		}
		row := map[string]string{}
		for k, v := range raw {
			switch x := v.(type) {
			case string:
				row[k] = x
			default:
				b, _ := json.Marshal(x)
				row[k] = string(b)
			}
		}
		base := strings.TrimSuffix(filepath.Base(row["item"]), filepath.Ext(row["item"]))
		id, err := strconv.ParseInt(strings.TrimPrefix(base, "u"), 10, 64)
		if err != nil || !strings.HasPrefix(base, "u") {
			continue
		}
		// MachineFriends writes "ok" or "wrong: why"; keep just the label.
		if c := row["_check"]; strings.HasPrefix(c, "wrong") {
			row["_check"] = "wrong"
		}
		out[id] = row
	}
	return out, sc.Err()
}

func (t *Ticker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}
