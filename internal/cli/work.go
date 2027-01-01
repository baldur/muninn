package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/baldur/muninn/internal/work"
)

const workUsage = `muninn work: enrich the archive with local models through MachineFriends

  muninn work install            make the vault a local-only MachineFriends chore
  muninn work plan [--dry-run] [--include-summarized]
                                 triage items into units and route each to a recipe
  muninn work tick               one step: collect a finished batch, plan, submit the next
  muninn work status             units per recipe and state, recent batches
  muninn work run [--batches N]  without MachineFriends: run batches on Ollama now, until done
  muninn work retry              put parked units back in the queue
  muninn work recipes            what each recipe asks, and which model would do it
  muninn work trial ...          measure which local model does a recipe best (muninn work trial help)
`

// newMF is swapped in tests.
var newMF = func() work.MF { return work.NewCLI() }

// engine returns what runs the model work for this vault, and whether the
// MachineFriends local-only manifest is required.
func engine(e *env) (work.MF, bool, error) {
	switch e.v.Config.Engine.Kind {
	case "", "machinefriends":
		return newMF(), true, nil
	case "ollama":
		cfg := e.v.Config.Engine
		if cfg.TextModel == "" {
			return nil, false, fmt.Errorf("[engine] kind = \"ollama\" needs text_model in config.toml")
		}
		o, err := work.NewOllama(cfg.OllamaHost, cfg.TextModel, cfg.VisionModel, e.v.Path("work", "ollama"))
		return o, false, err
	}
	return nil, false, fmt.Errorf("unknown [engine] kind %q", e.v.Config.Engine.Kind)
}

func cmdWork(args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(out, workUsage)
		return nil
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "install":
		return workInstall(rest, out)
	case "plan":
		return workPlan(rest, out)
	case "tick":
		return workTick(rest, out)
	case "status":
		return workStatus(rest, out)
	case "retry":
		return workRetry(rest, out)
	case "run":
		return workRun(rest, out)
	case "recipes":
		return workRecipes(rest, out)
	case "trial":
		return workTrial(rest, out)
	}
	return fmt.Errorf("unknown work command %q\n\n%s", sub, workUsage)
}

func workInstall(args []string, out io.Writer) error {
	fs, vp := newFlags("work install")
	every := fs.Int("every", 30, "minutes between ticks when idle")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	manifest := map[string]any{
		"cloud": "never",
		"chore": map[string]any{
			"name":             "muninn",
			"command":          []string{exe, "work", "tick", "--vault", e.v.Root},
			"interval_minutes": *every,
			"priority":         -5,
			"goal":             "enrich every item in the muninn vault with local models",
		},
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(e.v.Path(".machinefriends.json"), append(b, '\n'), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "wrote %s (cloud: never)\n\nhand it to the worker:\n  machinefriends chore add %s\n  machinefriends status\n",
		e.v.Path(".machinefriends.json"), e.v.Root)
	return nil
}

func workPlan(args []string, out io.Writer) error {
	fs, vp := newFlags("work plan")
	dry := fs.Bool("dry-run", false, "show what would be planned without changing the queue")
	inc := fs.Bool("include-summarized", false, "also plan threads that already have a summary (e.g. from the pilot)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	st, err := work.Plan(context.Background(), e.l, work.PlanOptions{
		OwnerEmails: e.v.Config.OwnerEmails, OwnerName: e.v.Config.OwnerName, IncludeSummarized: *inc, DryRun: *dry,
	})
	if err != nil {
		return err
	}
	if *dry {
		fmt.Fprintln(out, "dry run: nothing changed")
	}
	fmt.Fprintf(out, "threads %s; skipped %s (spam/trash only), %s (already summarized)\n",
		num(st.Threads), num(st.SkippedSpamTrash), num(st.SkippedSummarized))
	if st.Reprioritized > 0 {
		fmt.Fprintf(out, "moved %s queued units to their current priority\n", num(st.Reprioritized))
	}
	if st.Withdrawn > 0 {
		fmt.Fprintf(out, "withdrew %s queued units of threads skipped now (summarized since they were queued, or spam/trash only)\n", num(st.Withdrawn))
	}
	fmt.Fprintf(out, "units   %s new, %s grown since last plan, %s unchanged\n", num(st.New), num(st.Updated), num(st.Unchanged))
	names := make([]string, 0, len(st.ByRecipe))
	for n := range st.ByRecipe {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(out, "  %-20s %s\n", n, num(st.ByRecipe[n]))
	}
	if !st.OwnerKnown {
		fmt.Fprintln(out, "\nnote: owner_emails is empty in config.toml, so muninn can't tell your own mail from others'; conversations are found by human senders only")
	}
	return nil
}

func workTick(args []string, out io.Writer) error {
	fs, vp := newFlags("work tick")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	mf, needManifest, err := engine(e)
	if err != nil {
		return err
	}
	t := &work.Ticker{V: e.v, L: e.l, MF: mf, Models: e.v.Config.Models, Skip: e.v.Config.Skip, Turns: e.v.Config.Turns, RequireManifest: needManifest}
	rep, err := t.Tick(context.Background())
	if p := os.Getenv("MF_REPORT"); p != "" {
		b, _ := json.Marshal(rep)
		os.WriteFile(p, b, 0o600)
	}
	fmt.Fprintf(out, "%s: %s (%s left, %s done)\n", rep.Verdict, rep.Summary, num(rep.Remaining), num(rep.Done))
	return err
}

func workStatus(args []string, out io.Writer) error {
	fs, vp := newFlags("work status")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	if err := work.ManifestOK(e.v); err != nil {
		fmt.Fprintf(out, "not installed: %v\n\n", err)
	}
	rows, err := e.l.DB.Query(`SELECT recipe, state, count(*) FROM work_units GROUP BY 1, 2`)
	if err != nil {
		return err
	}
	type counts struct{ pending, submitted, done, parked int }
	byRecipe := map[string]*counts{}
	var names []string
	for rows.Next() {
		var r, s string
		var n int
		rows.Scan(&r, &s, &n)
		c := byRecipe[r]
		if c == nil {
			c = &counts{}
			byRecipe[r] = c
			names = append(names, r)
		}
		switch s {
		case "pending":
			c.pending = n
		case "submitted":
			c.submitted = n
		case "done":
			c.done = n
		case "parked":
			c.parked = n
		}
	}
	rows.Close()
	if len(names) == 0 {
		fmt.Fprintln(out, "no work planned yet: `muninn work plan`")
		return nil
	}
	sort.Strings(names)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RECIPE\tPENDING\tIN BATCH\tDONE\tPARKED")
	for _, n := range names {
		c := byRecipe[n]
		label := n
		if slices.Contains(e.v.Config.Skip, n) {
			label += " (skipped)"
		} else if slices.Contains(e.v.Config.Turns, n) {
			label += " (takes turns)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", label, num(c.pending), num(c.submitted), num(c.done), num(c.parked))
	}
	tw.Flush()

	brows, err := e.l.DB.Query(`SELECT id, task_id, recipe, model, rigor, n_units, state, verdict, coalesce(confidence, 0), n_ok, n_redo, submitted_at
		FROM work_batches ORDER BY id DESC LIMIT 8`)
	if err != nil {
		return err
	}
	defer brows.Close()
	fmt.Fprintln(out)
	tw = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "BATCH\tTASK\tRECIPE\tMODEL\tRIGOR\tUNITS\tSTATE\tVERDICT\tOK/REDO\tSUBMITTED")
	any := false
	for brows.Next() {
		any = true
		var id, nu, ok, redo int
		var task, recipe, model, rigor, state, verdict, sub string
		var conf float64
		brows.Scan(&id, &task, &recipe, &model, &rigor, &nu, &state, &verdict, &conf, &ok, &redo, &sub)
		v := verdict
		if v != "" {
			v = fmt.Sprintf("%s %.2f", verdict, conf)
		} else {
			v = "-"
		}
		if t, err := time.Parse(time.RFC3339, sub); err == nil {
			sub = t.Format("2 Jan 15:04")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%d/%d\t%s\n", id, task, recipe, model, rigor, nu, state, v, ok, redo, sub)
	}
	if any {
		tw.Flush()
	} else {
		fmt.Fprintln(out, "no batches yet")
	}
	return nil
}

func workRetry(args []string, out io.Writer) error {
	fs, vp := newFlags("work retry")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	r, err := e.l.DB.Exec(`UPDATE work_units SET state = 'pending', attempts = 1 WHERE state = 'parked'`)
	if err != nil {
		return err
	}
	n, _ := r.RowsAffected()
	fmt.Fprintf(out, "%d parked units back in the queue (they'll get the stricter check)\n", n)
	return nil
}

func workRecipes(args []string, out io.Writer) error {
	fs, vp := newFlags("work recipes")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	overrides := map[string]string{}
	sources := map[string]string{}
	if e, err := open(*vp); err == nil {
		for n := range work.Recipes {
			overrides[n], sources[n] = work.ModelFor(context.Background(), e.l, e.v.Config.Models, n)
		}
		e.Close()
	}
	var caps *work.Caps
	capsErr := fmt.Errorf("no engine")
	if e, err := open(*vp); err == nil {
		if mf, _, err := engine(e); err == nil {
			caps, capsErr = mf.Capabilities(context.Background())
		} else {
			capsErr = err
		}
		e.Close()
	} else {
		caps, capsErr = newMF().Capabilities(context.Background())
	}
	names := make([]string, 0, len(work.Recipes))
	for n := range work.Recipes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		r := work.Recipes[n]
		model := "(machinefriends unavailable)"
		if capsErr == nil {
			if m, err := work.PickModel(caps, r, overrides[n]); err == nil {
				model = fmt.Sprintf("%s (%s, strength %d)", m.Name, m.Model, m.Strength)
				switch {
				case m.Name == overrides[n] && sources[n] == "trial":
					model += ", chosen by trial"
				case m.Name == overrides[n] && sources[n] == "config":
					model += ", set in config.toml"
				}
			} else {
				model = err.Error()
			}
		}
		fields := ""
		for i, f := range r.Schema {
			if i > 0 {
				fields += ", "
			}
			fields += f.Name
		}
		fmt.Fprintf(out, "%s\n  needs %s, strength ≥%d, rigor %s, %d per batch\n  model %s\n  fields %s\n  goal  %s\n\n",
			r.PromptVersion(), r.Needs, r.MinStrength, r.Rigor, r.BatchSize, model, fields, r.Goal)
	}
	return nil
}

func workRun(args []string, out io.Writer) error {
	fs, vp := newFlags("work run")
	batches := fs.Int("batches", 0, "stop after this many batches (0 = until the queue is empty)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	mf, needManifest, err := engine(e)
	if err != nil {
		return err
	}
	if needManifest {
		return fmt.Errorf("with MachineFriends the worker runs batches when the Mac is free: `muninn work install`, then `machinefriends chore add`. " +
			"To run now without it, set [engine] kind = \"ollama\" in config.toml")
	}
	t := &work.Ticker{V: e.v, L: e.l, MF: mf, Models: e.v.Config.Models, Skip: e.v.Config.Skip, Turns: e.v.Config.Turns}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	for n := 0; ; n++ {
		rep, err := t.Tick(ctx)
		fmt.Fprintf(out, "%s: %s (%s left, %s done)\n", rep.Verdict, rep.Summary, num(rep.Remaining), num(rep.Done))
		if err != nil {
			return err
		}
		if rep.Next == "" || (*batches > 0 && n >= *batches) {
			return nil
		}
	}
}
