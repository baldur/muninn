package work

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/baldur/muninn/internal/ledger"
)

// A trial sends the same sample of a recipe's units to every eligible local
// model and measures, per model, how often MachineFriends' checker judged
// the result correct and how long the model took. Nothing a model wrote is
// kept: trial results are counted, not stored as derivations, and the units
// stay in the queue for the real run.

// TrialChunk is the size of one trial task. MachineFriends' evaluator checks
// up to five items of a data task itself (evalSample in its worker), so with
// five per task every item gets a second model's verdict.
const TrialChunk = 5

// minChecked is how many checked items a model needs before a trial
// recommends it.
const minChecked = 10

type TrialOptions struct {
	Recipe string
	N      int      // units to sample (default 20)
	Models []string // limit to these; default every eligible local model
}

type TrialStart struct {
	ID     int64
	Units  int
	Models []string
	Tasks  int
}

// StartTrial renders a sample of pending units once and submits it to each model.
func (t *Ticker) StartTrial(ctx context.Context, caps *Caps, opt TrialOptions) (TrialStart, error) {
	var st TrialStart
	r, ok := Recipes[opt.Recipe]
	if !ok {
		return st, fmt.Errorf("unknown recipe %q (see muninn work recipes)", opt.Recipe)
	}
	if opt.N <= 0 {
		opt.N = 20
	}
	var models []ModelCap
	for _, m := range Eligible(caps, r) {
		if len(opt.Models) == 0 || contains(opt.Models, m.Name) {
			models = append(models, m)
		}
	}
	if len(models) == 0 {
		return st, fmt.Errorf("no eligible local model for %s", r.Name)
	}

	// A spread-out, repeatable sample: order pending units by a multiplicative hash of their id.
	rows, err := t.L.DB.QueryContext(ctx, `SELECT id, unit_key, item_ids FROM work_units
		WHERE recipe = ? AND state = 'pending' ORDER BY (id * 2654435761) % 4294967296 LIMIT ?`, r.Name, opt.N)
	if err != nil {
		return st, err
	}
	var units []pendingUnit
	for rows.Next() {
		var u pendingUnit
		var ids string
		rows.Scan(&u.ID, &u.Key, &ids)
		json.Unmarshal([]byte(ids), &u.ItemIDs)
		u.Recipe = r.Name
		units = append(units, u)
	}
	rows.Close()
	if len(units) == 0 {
		return st, fmt.Errorf("no pending %s units to sample; run muninn work plan first", r.Name)
	}

	now := t.now().Format(time.RFC3339)
	res, err := t.L.DB.ExecContext(ctx, `INSERT INTO trials(recipe, prompt_version, n_units, dir, created_at) VALUES (?, ?, 0, '', ?)`,
		r.Name, r.PromptVersion(), now)
	if err != nil {
		return st, err
	}
	st.ID, _ = res.LastInsertId()
	relDir := filepath.Join("work", "trials", fmt.Sprintf("%06d", st.ID))

	budget := DefaultBudget
	if caps.Limits.MaxItemChars > 0 {
		budget = caps.Limits.MaxItemChars - 400
	}
	// Render once; every model sees exactly the same files.
	var parts [][]string // file names per part
	part := -1
	for _, u := range units {
		ext, data, err := t.render(ctx, u, budget)
		if err != nil {
			continue
		}
		if part < 0 || len(parts[part]) == TrialChunk {
			parts = append(parts, nil)
			part++
		}
		dir := t.V.Path(relDir, fmt.Sprintf("p%d", part))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return st, err
		}
		name := fmt.Sprintf("u%d%s", u.ID, ext)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return st, err
		}
		parts[part] = append(parts[part], name)
		st.Units++
	}
	if st.Units == 0 {
		t.L.DB.ExecContext(ctx, `DELETE FROM trials WHERE id = ?`, st.ID)
		return st, errors.New("none of the sampled units could be packaged")
	}
	t.L.DB.ExecContext(ctx, `UPDATE trials SET n_units = ?, dir = ? WHERE id = ?`, st.Units, relDir, st.ID)

	for _, m := range models {
		for p, names := range parts {
			title := fmt.Sprintf("muninn trial %d %s %s (part %d/%d)", st.ID, r.PromptVersion(), m.Name, p+1, len(parts))
			taskID, err := t.MF.Submit(ctx, SubmitRequest{
				Project: t.V.Root, InputDir: t.V.Path(relDir, fmt.Sprintf("p%d", p)), Schema: r.SchemaJSON(),
				Rigor: r.Rigor, Model: m.Name, Title: title, Goal: r.Goal,
			})
			if err != nil {
				return st, fmt.Errorf("submitting to %s: %w", m.Name, err)
			}
			if _, err := t.L.DB.ExecContext(ctx, `INSERT INTO trial_tasks(trial_id, model, part, task_id, n_items, state, submitted_at)
				VALUES (?, ?, ?, ?, ?, 'submitted', ?)`, st.ID, m.Name, p, taskID, len(names), now); err != nil {
				return st, err
			}
			st.Tasks++
		}
		st.Models = append(st.Models, m.Name)
	}
	return st, nil
}

// CollectTrials reads every finished trial task: counts only.
func (t *Ticker) CollectTrials(ctx context.Context) (collected, waiting int, err error) {
	rows, err := t.L.DB.QueryContext(ctx, `SELECT id, model, task_id, n_items FROM trial_tasks WHERE state = 'submitted'`)
	if err != nil {
		return 0, 0, err
	}
	type tt struct {
		id     int64
		model  string
		task   string
		nItems int
	}
	var tasks []tt
	for rows.Next() {
		var x tt
		rows.Scan(&x.id, &x.model, &x.task, &x.nItems)
		tasks = append(tasks, x)
	}
	rows.Close()
	for _, x := range tasks {
		task, err := t.MF.Show(ctx, x.task)
		if err != nil {
			return collected, waiting, err
		}
		if !task.Terminal() {
			waiting++
			continue
		}
		var ok, wrong, unchecked, errs int
		seen := 0
		for _, a := range task.Artifacts {
			if !strings.HasSuffix(a, "results.jsonl") {
				continue
			}
			results, err := readResults(a)
			if err != nil {
				return collected, waiting, err
			}
			for _, row := range results {
				seen++
				switch {
				case row["_error"] != "":
					errs++
				case row["_check"] == "ok":
					ok++
				case row["_check"] == "wrong":
					wrong++
				default:
					unchecked++
				}
			}
		}
		errs += max(x.nItems-seen, 0) // no result at all
		var secs float64
		var outTok, rounds int
		for _, a := range task.Attempts {
			if a.Role != "execute" || a.Model != x.model || a.Ended.IsZero() {
				continue
			}
			secs += a.Ended.Sub(a.Started).Seconds()
			outTok += a.OutTok
			rounds++
		}
		if _, err := t.L.DB.ExecContext(ctx, `UPDATE trial_tasks SET state = 'collected', verdict = ?, ok = ?, wrong = ?, unchecked = ?,
			errors = ?, exec_seconds = ?, out_tokens = ?, exec_rounds = ?, collected_at = ? WHERE id = ?`,
			verdictOr(task), ok, wrong, unchecked, errs, secs, outTok, rounds, t.now().Format(time.RFC3339), x.id); err != nil {
			return collected, waiting, err
		}
		collected++
	}
	// Inputs are no longer needed once every task of a trial is collected.
	drows, err := t.L.DB.QueryContext(ctx, `SELECT id, dir FROM trials WHERE dir != '' AND NOT EXISTS
		(SELECT 1 FROM trial_tasks tt WHERE tt.trial_id = trials.id AND tt.state = 'submitted')`)
	if err == nil {
		var done []struct {
			id  int64
			dir string
		}
		for drows.Next() {
			var d struct {
				id  int64
				dir string
			}
			drows.Scan(&d.id, &d.dir)
			done = append(done, d)
		}
		drows.Close()
		for _, d := range done {
			os.RemoveAll(t.V.Path(d.dir))
			t.L.DB.ExecContext(ctx, `UPDATE trials SET dir = '' WHERE id = ?`, d.id)
		}
	}
	return collected, waiting, nil
}

// TrialScore is one model's showing in a recipe's trials at its current prompt version.
type TrialScore struct {
	Recipe, PromptVersion, Model string
	Tasks, Done                  int
	Items, OK, Wrong, Unchecked  int
	Errors                       int
	Seconds                      float64
	OutTokens                    int
	Redos                        int // tasks with more than one execute round
	Verdicts                     map[string]int
}

func (s TrialScore) Checked() int { return s.OK + s.Wrong }

// PassRate is the share of checked items judged correct; items with no
// usable result count against it.
func (s TrialScore) PassRate() float64 {
	n := s.Checked() + s.Errors
	if n == 0 {
		return 0
	}
	return float64(s.OK) / float64(n)
}

func (s TrialScore) SecondsPerItem() float64 {
	if s.Items == 0 || s.Seconds == 0 {
		return 0
	}
	return s.Seconds / float64(s.Items)
}

func (s TrialScore) TokensPerSecond() float64 {
	if s.Seconds == 0 {
		return 0
	}
	return float64(s.OutTokens) / s.Seconds
}

// TrialScores sums trials per recipe, prompt version and model.
func TrialScores(ctx context.Context, l *ledger.Ledger) ([]TrialScore, error) {
	rows, err := l.DB.QueryContext(ctx, `SELECT t.recipe, t.prompt_version, tt.model, tt.state, tt.verdict, tt.n_items,
		tt.ok, tt.wrong, tt.unchecked, tt.errors, tt.exec_seconds, tt.out_tokens, tt.exec_rounds
		FROM trial_tasks tt JOIN trials t ON t.id = tt.trial_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[string]*TrialScore{}
	var keys []string
	for rows.Next() {
		var recipe, pv, model, state, verdict string
		var n, ok, wrong, unchecked, errs, outTok, rounds int
		var secs float64
		if err := rows.Scan(&recipe, &pv, &model, &state, &verdict, &n, &ok, &wrong, &unchecked, &errs, &secs, &outTok, &rounds); err != nil {
			return nil, err
		}
		k := pv + "\x00" + model
		s := by[k]
		if s == nil {
			s = &TrialScore{Recipe: recipe, PromptVersion: pv, Model: model, Verdicts: map[string]int{}}
			by[k] = s
			keys = append(keys, k)
		}
		s.Tasks++
		if state != "collected" {
			continue
		}
		s.Done++
		s.Items += n
		s.OK += ok
		s.Wrong += wrong
		s.Unchecked += unchecked
		s.Errors += errs
		s.Seconds += secs
		s.OutTokens += outTok
		if rounds > 1 {
			s.Redos++
		}
		s.Verdicts[verdict]++
	}
	sort.Strings(keys)
	out := make([]TrialScore, 0, len(keys))
	for _, k := range keys {
		out = append(out, *by[k])
	}
	return out, rows.Err()
}

// Recommend picks the best model among a recipe's scores at one prompt
// version: highest pass rate; within five points, the faster one. It
// returns "" while any model has too few checked items or tasks still run.
func Recommend(scores []TrialScore) (string, string) {
	var cands []TrialScore
	for _, s := range scores {
		if s.Done < s.Tasks {
			return "", "trial still running"
		}
		if s.Checked()+s.Errors < minChecked {
			return "", fmt.Sprintf("%s has %d checked items; a recommendation needs %d", s.Model, s.Checked()+s.Errors, minChecked)
		}
		cands = append(cands, s)
	}
	if len(cands) == 0 {
		return "", "no trial"
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if d := a.PassRate() - b.PassRate(); d > 0.05 || d < -0.05 {
			return d > 0
		}
		as, bs := a.SecondsPerItem(), b.SecondsPerItem()
		if as > 0 && bs > 0 && as != bs {
			return as < bs
		}
		return a.PassRate() > b.PassRate()
	})
	best := cands[0]
	why := fmt.Sprintf("%.0f%% passed", 100*best.PassRate())
	if len(cands) > 1 {
		why += fmt.Sprintf(" vs %.0f%% for %s", 100*cands[1].PassRate(), cands[1].Model)
		if d := best.PassRate() - cands[1].PassRate(); d <= 0.05 && d >= -0.05 {
			why += "; about the same, so the faster one"
		}
	}
	return best.Model, why
}

// Adopt makes model the one muninn pins a recipe's work to (a model set
// in config.toml [models] still wins). An empty model clears it.
func Adopt(ctx context.Context, l *ledger.Ledger, recipe, model string) error {
	if model == "" {
		_, err := l.DB.ExecContext(ctx, `DELETE FROM kv WHERE k = ?`, "model:"+recipe)
		return err
	}
	_, err := l.DB.ExecContext(ctx, `INSERT OR REPLACE INTO kv(k, v) VALUES (?, ?)`, "model:"+recipe, model)
	return err
}

// ModelFor returns the model override for a recipe, and where it came from:
// config.toml [models] first, then a model adopted from a trial.
func ModelFor(ctx context.Context, l *ledger.Ledger, config map[string]string, recipe string) (model, source string) {
	if m := config[recipe]; m != "" {
		return m, "config"
	}
	var m string
	if err := l.DB.QueryRowContext(ctx, `SELECT v FROM kv WHERE k = ?`, "model:"+recipe).Scan(&m); err == nil && m != "" {
		return m, "trial"
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", ""
	}
	return "", ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
