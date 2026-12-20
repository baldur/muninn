package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/baldur/muninn/internal/work"
)

const trialUsage = `muninn work trial: measure which local model does a recipe best

  muninn work trial RECIPE [--n 20] [--models a,b]
                                 send the same sample of pending units to each eligible model
  muninn work trial              collect finished trial tasks; scores and a recommendation
  muninn work trial adopt RECIPE [MODEL]
                                 pin RECIPE to MODEL (default: the recommendation)
  muninn work trial clear RECIPE go back to the automatic pick

Scores are counts and timings only: how many items MachineFriends' checker
judged correct, seconds per item, tokens per second. Trial output is never
stored, and the sampled units stay in the queue. A model in config.toml
[models] wins over an adopted one.
`

func workTrial(args []string, out io.Writer) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(out, trialUsage)
		return nil
	}
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "adopt":
		return trialAdopt(args, out, false)
	case "clear":
		return trialAdopt(args, out, true)
	case "", "status":
		return trialStatus(args, out)
	}
	return trialStart(sub, args, out)
}

func trialTicker(e *env) (*work.Ticker, error) {
	if k := e.v.Config.Engine.Kind; k != "" && k != "machinefriends" {
		return nil, errors.New("trials compare MachineFriends' local models; the ollama engine runs one model per kind")
	}
	if err := work.ManifestOK(e.v); err != nil {
		return nil, err
	}
	return &work.Ticker{V: e.v, L: e.l, MF: newMF(), Models: e.v.Config.Models, RequireManifest: true}, nil
}

func trialStart(recipe string, args []string, out io.Writer) error {
	fs, vp := newFlags("work trial")
	n := fs.Int("n", 20, "units to sample")
	models := fs.String("models", "", "comma-separated model names (default: every eligible local model)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	t, err := trialTicker(e)
	if err != nil {
		return err
	}
	ctx := context.Background()
	caps, err := t.MF.Capabilities(ctx)
	if err == nil {
		err = work.CheckCaps(caps)
	}
	if err != nil {
		return err
	}
	opt := work.TrialOptions{Recipe: recipe, N: *n}
	if *models != "" {
		opt.Models = strings.Split(*models, ",")
	}
	st, err := t.StartTrial(ctx, caps, opt)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "trial %d: %d %s units to %s (%d tasks of up to %d, so every item is checked)\n",
		st.ID, st.Units, recipe, strings.Join(st.Models, ", "), st.Tasks, work.TrialChunk)
	fmt.Fprintln(out, "see how it goes with: muninn work trial")
	return nil
}

func trialStatus(args []string, out io.Writer) error {
	fs, vp := newFlags("work trial")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	ctx := context.Background()
	if t, err := trialTicker(e); err == nil {
		if c, w, err := t.CollectTrials(ctx); err != nil {
			fmt.Fprintf(out, "could not reach machinefriends: %v\n\n", err)
		} else if c > 0 || w > 0 {
			fmt.Fprintf(out, "collected %d trial tasks, %d still running\n\n", c, w)
		}
	}
	scores, err := work.TrialScores(ctx, e.l)
	if err != nil {
		return err
	}
	if len(scores) == 0 {
		fmt.Fprint(out, "no trials yet\n\n"+trialUsage)
		return nil
	}
	current := map[string]bool{}
	for _, r := range work.Recipes {
		current[r.PromptVersion()] = true
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RECIPE\tMODEL\tTASKS\tCHECKED\tPASSED\tNO RESULT\tSEC/ITEM\tTOK/S\tREDOS")
	byPV := map[string][]work.TrialScore{}
	var order []string
	for _, s := range scores {
		if _, ok := byPV[s.PromptVersion]; !ok {
			order = append(order, s.PromptVersion)
		}
		byPV[s.PromptVersion] = append(byPV[s.PromptVersion], s)
		pv := s.PromptVersion
		if !current[pv] {
			pv += " (old)"
		}
		passed, secs, tps := "-", "-", "-"
		if s.Checked()+s.Errors > 0 {
			passed = fmt.Sprintf("%d (%.0f%%)", s.OK, 100*s.PassRate())
		}
		if v := s.SecondsPerItem(); v > 0 {
			secs = fmt.Sprintf("%.1f", v)
		}
		if v := s.TokensPerSecond(); v > 0 {
			tps = fmt.Sprintf("%.0f", v)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%d\t%s\t%d\t%s\t%s\t%d\n", pv, s.Model, s.Done, s.Tasks, s.Checked(), passed, s.Errors, secs, tps, s.Redos)
	}
	tw.Flush()
	fmt.Fprintln(out)
	for _, pv := range order {
		if !current[pv] {
			continue
		}
		recipe := byPV[pv][0].Recipe
		best, why := work.Recommend(byPV[pv])
		pinned, src := work.ModelFor(ctx, e.l, e.v.Config.Models, recipe)
		now := "automatic pick"
		if pinned != "" {
			now = pinned + " (" + map[string]string{"config": "set in config.toml", "trial": "adopted"}[src] + ")"
		}
		if best == "" {
			fmt.Fprintf(out, "%s: no recommendation yet: %s; now %s\n", recipe, why, now)
			continue
		}
		fmt.Fprintf(out, "%s: recommend %s (%s); now %s\n", recipe, best, why, now)
		if pinned != best {
			fmt.Fprintf(out, "  adopt with: muninn work trial adopt %s\n", recipe)
		}
	}
	return nil
}

func trialAdopt(args []string, out io.Writer, clear bool) error {
	fs, vp := newFlags("work trial adopt")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return errors.New("usage: muninn work trial adopt RECIPE [MODEL] | clear RECIPE")
	}
	recipe := pos[0]
	r, ok := work.Recipes[recipe]
	if !ok {
		return fmt.Errorf("unknown recipe %q", recipe)
	}
	e, err := open(*vp)
	if err != nil {
		return err
	}
	defer e.Close()
	ctx := context.Background()
	if clear {
		if err := work.Adopt(ctx, e.l, recipe, ""); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s: back to the automatic pick\n", recipe)
		return nil
	}
	model := ""
	if len(pos) > 1 {
		model = pos[1]
	} else {
		scores, err := work.TrialScores(ctx, e.l)
		if err != nil {
			return err
		}
		var mine []work.TrialScore
		for _, s := range scores {
			if s.PromptVersion == r.PromptVersion() {
				mine = append(mine, s)
			}
		}
		var why string
		if model, why = work.Recommend(mine); model == "" {
			return fmt.Errorf("no recommendation for %s: %s (name a model to adopt it anyway)", r.PromptVersion(), why)
		}
	}
	if err := work.Adopt(ctx, e.l, recipe, model); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: new work goes to %s\n", recipe, model)
	if m := e.v.Config.Models[recipe]; m != "" && m != model {
		fmt.Fprintf(out, "note: config.toml [models] sets %s for %s, and that still wins\n", m, recipe)
	}
	return nil
}
