package work

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// finishTrial completes a trial task: `wrong` of its items judged wrong, the
// rest ok, with one execute attempt of secs seconds by model.
func (f *fakeMF) finishTrial(id, dir, model string, names []string, wrong int, secs float64) {
	p := filepath.Join(dir, id+"-results.jsonl")
	var b strings.Builder
	for i, n := range names {
		row := map[string]string{"item": "inputs/" + n, "_model": model, "summary": "invented", "_check": "ok"}
		if i < wrong {
			row["_check"] = "wrong: invented reason"
		}
		line, _ := json.Marshal(row)
		b.Write(append(line, '\n'))
	}
	os.WriteFile(p, []byte(b.String()), 0o600)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	*f.tasks[id] = Task{ID: id, State: "done", Verdict: "accepted", Artifacts: []string{p}, Attempts: []Attempt{
		{Model: "local-coder", Role: "understand", Started: start, Ended: start.Add(time.Minute)},
		{Model: model, Role: "execute", Started: start, Ended: start.Add(time.Duration(secs * float64(time.Second))), OutTok: int(secs * 20)},
	}}
}

func TestTrial(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 12; i++ {
		th := fmt.Sprintf("t%d", i)
		e.email(t, th, "Ada Example <ada@example.com>", day(2019, 1, 1+i), "Invented question "+th)
		e.email(t, th, "Me <"+owner+">", day(2019, 1, 2+i), "Invented answer "+th)
	}
	os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)
	mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
	tk := &Ticker{V: e.v, L: e.l, MF: mf, RequireManifest: true}
	ctx := context.Background()
	if _, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}}); err != nil {
		t.Fatal(err)
	}
	var pending int
	e.l.DB.QueryRow(`SELECT count(*) FROM work_units WHERE recipe = 'email-conversation' AND state = 'pending'`).Scan(&pending)
	if pending != 12 {
		t.Fatalf("want 12 pending conversation units, got %d", pending)
	}

	st, err := tk.StartTrial(ctx, mf.caps, TrialOptions{Recipe: "email-conversation", N: 12})
	if err != nil {
		t.Fatal(err)
	}
	// Eligible: the two local strength-3 text-capable models; never the cloud.
	sort.Strings(st.Models)
	if fmt.Sprint(st.Models) != "[local-big local-multi]" || st.Units != 12 || st.Tasks != 6 {
		t.Fatalf("trial: %+v", st)
	}
	inputs := map[string][]string{}
	for i, s := range mf.submitted {
		if len(mf.inputs[i]) > TrialChunk {
			t.Errorf("task of %d items: the checker only looks at %d", len(mf.inputs[i]), TrialChunk)
		}
		if s.Rigor != "standard" || !strings.HasPrefix(s.Model, "local-") {
			t.Errorf("submission: %+v", s)
		}
		inputs[s.Model] = append(inputs[s.Model], mf.inputs[i]...)
	}
	if fmt.Sprint(inputs["local-big"]) != fmt.Sprint(inputs["local-multi"]) {
		t.Errorf("models must see the same items:\n%v\n%v", inputs["local-big"], inputs["local-multi"])
	}
	// The sampled units stay in the queue for the real run.
	e.l.DB.QueryRow(`SELECT count(*) FROM work_units WHERE recipe = 'email-conversation' AND state = 'pending'`).Scan(&pending)
	if pending != 12 {
		t.Errorf("trial took units out of the queue: %d pending", pending)
	}
	if best, _ := Recommend(mustScores(t, tk)); best != "" {
		t.Errorf("no recommendation while tasks run, got %s", best)
	}

	// local-multi is better here, against the text-model tie-break; local-big is faster.
	dir := t.TempDir()
	for i, s := range mf.submitted {
		id := fmt.Sprintf("task-%d", i+1)
		if s.Model == "local-big" {
			mf.finishTrial(id, dir, s.Model, mf.inputs[i], 2, 10)
		} else {
			mf.finishTrial(id, dir, s.Model, mf.inputs[i], 0, 40)
		}
	}
	c, w, err := tk.CollectTrials(ctx)
	if err != nil || c != 6 || w != 0 {
		t.Fatalf("collect: %d %d %v", c, w, err)
	}
	if _, err := os.Stat(e.v.Path("work", "trials", fmt.Sprintf("%06d", st.ID))); !os.IsNotExist(err) {
		t.Error("trial inputs should be removed once collected")
	}
	var derivs int
	e.l.DB.QueryRow(`SELECT count(*) FROM derivations`).Scan(&derivs)
	if derivs != 0 {
		t.Errorf("trial output must not be stored, got %d derivations", derivs)
	}
	scores := mustScores(t, tk)
	for _, s := range scores {
		if s.Model == "local-big" && (s.OK != 6 || s.Wrong != 6 || s.SecondsPerItem() < 2 || s.SecondsPerItem() > 3) {
			t.Errorf("local-big: %+v (%.2f s/item)", s, s.SecondsPerItem())
		}
		if s.Model == "local-multi" && (s.OK != 12 || s.PassRate() != 1) {
			t.Errorf("local-multi: %+v", s)
		}
	}
	best, why := Recommend(scores)
	if best != "local-multi" {
		t.Fatalf("recommend: %s (%s)", best, why)
	}

	// Adopting it pins new work; config.toml [models] still wins.
	if err := Adopt(ctx, e.l, "email-conversation", best); err != nil {
		t.Fatal(err)
	}
	mf.submitted, mf.inputs = nil, nil
	if _, err := tk.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(mf.submitted) != 1 || mf.submitted[0].Model != "local-multi" {
		t.Fatalf("after adopt: %+v", mf.submitted)
	}
	if m, src := ModelFor(ctx, e.l, map[string]string{"email-conversation": "local-big"}, "email-conversation"); m != "local-big" || src != "config" {
		t.Errorf("config should win: %s %s", m, src)
	}
}

// Within five points the faster model wins.
func TestRecommendPrefersFasterWhenClose(t *testing.T) {
	scores := []TrialScore{
		{Model: "slow", Tasks: 4, Done: 4, Items: 20, OK: 19, Wrong: 1, Seconds: 400},
		{Model: "fast", Tasks: 4, Done: 4, Items: 20, OK: 18, Wrong: 2, Seconds: 100},
	}
	if best, why := Recommend(scores); best != "fast" {
		t.Errorf("got %s (%s)", best, why)
	}
	scores[1].OK, scores[1].Wrong = 15, 5
	if best, _ := Recommend(scores); best != "slow" {
		t.Errorf("a clearly better model should win over a faster one, got %s", best)
	}
	scores[0].OK, scores[0].Wrong = 3, 1
	if best, _ := Recommend(scores); best != "" {
		t.Errorf("too few checked items: want no recommendation, got %s", best)
	}
}

func mustScores(t *testing.T, tk *Ticker) []TrialScore {
	t.Helper()
	s, err := TrialScores(context.Background(), tk.L)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
