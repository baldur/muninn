package work

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baldur/muninn/internal/ledger"
	"github.com/baldur/muninn/internal/vault"
)

// All data here is invented.

const owner = "owner@example.org"

type testEnv struct {
	v *vault.Vault
	l *ledger.Ledger
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	v, err := vault.Init(filepath.Join(t.TempDir(), "vault"))
	if err != nil {
		t.Fatal(err)
	}
	v.Config.OwnerEmails = []string{owner}
	l, err := ledger.Open(v.Ledger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if _, err := l.DB.Exec(`INSERT INTO exports(id, sha256, provider, adapter, original_name, raw_path, size, pulled_at, ingested_at, status)
		VALUES (1, 'x', 'gmail', 'gmail-mbox', 'f', 'r', 1, '2026-01-01', '2026-01-01T00:00:00Z', 'ingested')`); err != nil {
		t.Fatal(err)
	}
	return &testEnv{v: v, l: l}
}

var nextID = 0

func (e *testEnv) email(t *testing.T, thread, from string, ts time.Time, body string, labels ...string) {
	t.Helper()
	nextID++
	if labels == nil {
		labels = []string{"Inbox"}
	}
	meta, _ := json.Marshal(map[string]any{"from": from, "labels": labels})
	_, err := e.l.DB.Exec(`INSERT INTO items(export_id, provider, kind, external_id, ts, year, month, title, body, people, thread_key, alt_key, meta)
		VALUES (1, 'gmail', 'email', ?, ?, ?, ?, 'Invented subject', ?, '["Ada Example <ada@example.com>"]', ?, ?, ?)`,
		fmt.Sprintf("m%d@example.com", nextID), ts.Format(time.RFC3339), ts.Year(), int(ts.Month()), body, thread, thread, string(meta))
	if err != nil {
		t.Fatal(err)
	}
}

func day(y, m, d int) time.Time { return time.Date(y, time.Month(m), d, 12, 0, 0, 0, time.UTC) }

func unitsByKey(t *testing.T, l *ledger.Ledger) map[string]string {
	t.Helper()
	rows, err := l.DB.Query(`SELECT unit_key, recipe FROM work_units`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, r string
		rows.Scan(&k, &r)
		m[k] = r
	}
	return m
}

func TestTriageAndRouting(t *testing.T) {
	e := newEnv(t)
	// A real exchange with the owner.
	e.email(t, "conv", "Ada Example <ada@example.com>", day(2018, 1, 1), "Shall we hike in July?")
	e.email(t, "conv", "Me <"+owner+">", day(2018, 1, 2), "Yes!\n\nOn Mon, Ada wrote:\n> Shall we hike in July?")
	// A receipt.
	e.email(t, "shop", "Shop <no-reply@shop.example.com>", day(2019, 3, 3), "Your order of 2 invented items")
	// Spam only.
	e.email(t, "spam", "x <x@spam.example.com>", day(2019, 3, 3), "buy", "Spam")
	// A long single conversation.
	e.email(t, "long", "Bo Sample <bo@example.com>", day(2020, 5, 5), strings.Repeat("a long letter ", 1000))
	// A chat log with someone over many years: too big for one unit.
	for y := 2008; y <= 2012; y++ {
		for i := 0; i < 20; i++ {
			e.email(t, "gchat:cy@example.com", "Cy <cy@example.com>", day(y, 1+i%12, 1+i), strings.Repeat("chat line ", 60))
		}
	}
	// Already summarized by the pilot.
	e.email(t, "pilot", "Di <di@example.com>", day(2015, 1, 1), "old news")
	e.l.DB.Exec(`INSERT INTO derivations(target_key, kind, model, prompt_version, content, created_at) VALUES ('thread:pilot', 'summary', 'm', 'pilot-v1', '{}', 'now')`)

	st, err := Plan(context.Background(), e.l, PlanOptions{OwnerEmails: []string{owner}, Budget: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if st.SkippedSpamTrash != 1 || st.SkippedSummarized != 1 {
		t.Errorf("skips: %+v", st)
	}
	u := unitsByKey(t, e.l)
	want := map[string]string{
		"thread:conv": "email-conversation",
		"thread:shop": "email-bulk",
		"thread:long": "email-long",
	}
	for k, r := range want {
		if u[k] != r {
			t.Errorf("%s: got %q, want %q", k, u[k], r)
		}
	}
	// 20 chats a year of ~600 chars against a 2,000-char budget: each year
	// is packed into a few parts of up to ~4,000 chars, never one per month.
	for y := 2008; y <= 2012; y++ {
		n := 0
		for k := range u {
			if strings.HasPrefix(k, fmt.Sprintf("thread:gchat:cy@example.com#%d", y)) {
				n++
			}
		}
		if n < 2 || n > 4 {
			t.Errorf("year %d of the chat log: %d parts", y, n)
		}
	}
	if len(u) > 3+5*4 {
		t.Errorf("too many units: %d", len(u))
	}
	if _, ok := u["thread:pilot"]; ok {
		t.Error("pilot-summarized thread planned again")
	}

	// The owner's conversation outranks the receipt.
	var pc, pb int
	e.l.DB.QueryRow(`SELECT priority FROM work_units WHERE unit_key = 'thread:conv'`).Scan(&pc)
	e.l.DB.QueryRow(`SELECT priority FROM work_units WHERE unit_key = 'thread:shop'`).Scan(&pb)
	if pc <= pb {
		t.Errorf("priorities: conversation %d, bulk %d", pc, pb)
	}

	// Planning again changes nothing; a grown thread goes back to pending.
	st, _ = Plan(context.Background(), e.l, PlanOptions{OwnerEmails: []string{owner}, Budget: 2000})
	if st.New != 0 || st.Updated != 0 {
		t.Errorf("replan: %+v", st)
	}
	e.l.DB.Exec(`UPDATE work_units SET state = 'done' WHERE unit_key = 'thread:conv'`)
	e.email(t, "conv", "Ada Example <ada@example.com>", day(2018, 1, 3), "Great, booked.")
	st, _ = Plan(context.Background(), e.l, PlanOptions{OwnerEmails: []string{owner}, Budget: 2000})
	var state string
	e.l.DB.QueryRow(`SELECT state FROM work_units WHERE unit_key = 'thread:conv'`).Scan(&state)
	if st.Updated != 1 || state != "pending" {
		t.Errorf("grown thread: %+v, state %s", st, state)
	}
}

func TestStripQuotes(t *testing.T) {
	got := StripQuotes("Yes, July.\n\nOn Mon, 1 Jan 2018, Ada wrote:\n> Shall we?\n> ok")
	if got != "Yes, July." {
		t.Errorf("%q", got)
	}
}

func TestPackThread(t *testing.T) {
	msgs := []renderedMessage{
		{Date: "2018-01-01", From: "a", Body: "short note"},
		{Date: "2018-01-02", From: "b", Body: strings.Repeat("long ", 2000)},
		{Date: "2018-01-03", From: "c", Body: strings.Repeat("longer ", 3000)},
	}
	text, condensed := packThread("Email thread: x\n\n", msgs, 3000)
	if !condensed || len(text) > 3000 {
		t.Fatalf("condensed=%v len=%d", condensed, len(text))
	}
	if !strings.Contains(text, "short note\n") || !strings.Contains(text, "[…]") {
		t.Errorf("short messages should stay whole, long ones cut:\n%s", text)
	}
	// Many messages: first ones and the most recent are kept.
	var many []renderedMessage
	for i := 0; i < 200; i++ {
		many = append(many, renderedMessage{Date: fmt.Sprintf("d%03d", i), From: "x", Body: strings.Repeat("w ", 100)})
	}
	text, _ = packThread("h\n", many, 4000)
	if len(text) > 4000 || !strings.Contains(text, "d000") || !strings.Contains(text, "d199") || !strings.Contains(text, "messages omitted") {
		t.Errorf("many messages: len %d", len(text))
	}
	// Small threads are untouched.
	if _, condensed := packThread("h\n", msgs[:1], 3000); condensed {
		t.Error("small thread condensed")
	}
}

// Capabilities shaped like a real MachineFriends with local and cloud models.
func testCaps() *Caps {
	c := &Caps{ContractVersion: "1.1.0", TaskKinds: []string{"chat", "data_per_item", "data_whole"}}
	c.Worker.Running = true
	c.Privacy.LocalOnlyEnforced = true
	c.Limits.MaxItemChars = 8000
	c.Models = []ModelCap{
		{Name: "local-coder", Model: "coder:30b", Strength: 2, Local: true},
		{Name: "local-gemma", Model: "gemma:26b", Strength: 2, Local: true, Vision: true, VisionOnly: true},
		{Name: "local-big", Model: "big:80b", Strength: 3, Local: true},
		{Name: "local-multi", Model: "multi", Strength: 3, Local: true, Vision: true},
		{Name: "cloud-huge", Model: "bedrock:huge", Strength: 5, Local: false},
		{Name: "cloud-eye", Model: "bedrock:eye", Strength: 4, Local: false, Vision: true},
	}
	return c
}

func TestPickModel(t *testing.T) {
	c := testCaps()
	m, err := PickModel(c, Recipes["email-conversation"], "")
	if err != nil || m.Name != "local-big" {
		t.Errorf("text, strong: %v %v", m.Name, err)
	}
	vision := Recipe{Name: "photo", Needs: NeedsVision, MinStrength: 2}
	if m, _ := PickModel(c, vision, ""); m.Name != "local-gemma" {
		t.Errorf("vision, fast: %v", m.Name)
	}
	vision.PreferStrong = true
	if m, _ := PickModel(c, vision, ""); m.Name != "local-multi" {
		t.Errorf("vision, strong: %v", m.Name)
	}
	if m, _ := PickModel(c, Recipes["email-bulk"], "local-multi"); m.Name != "local-multi" {
		t.Errorf("override: %v", m.Name)
	}
	if m, _ := PickModel(c, Recipes["email-bulk"], "cloud-huge"); m.Name == "cloud-huge" {
		t.Error("a cloud model must never be picked, even as an override")
	}
	if _, err := PickModel(c, Recipe{Name: "hard", Needs: NeedsText, MinStrength: 4}, ""); err == nil {
		t.Error("no local model is strength 4: want an error, not a cloud model")
	}
	bad := testCaps()
	bad.Privacy.LocalOnlyEnforced = false
	if CheckCaps(bad) == nil {
		t.Error("must refuse a MachineFriends that doesn't enforce local-only")
	}
}

// fakeMF records submissions and plays back task states.
type fakeMF struct {
	t         *testing.T
	caps      *Caps
	submitted []SubmitRequest
	inputs    [][]string // file names per submission
	tasks     map[string]*Task
}

func (f *fakeMF) Capabilities(context.Context) (*Caps, error) { return f.caps, nil }

func (f *fakeMF) Submit(_ context.Context, r SubmitRequest) (string, error) {
	f.submitted = append(f.submitted, r)
	entries, _ := os.ReadDir(r.InputDir)
	var names []string
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(r.InputDir, e.Name()))
		if len(b) > f.caps.Limits.MaxItemChars {
			f.t.Errorf("%s is %d chars, over the per-item limit", e.Name(), len(b))
		}
		names = append(names, e.Name())
	}
	f.inputs = append(f.inputs, names)
	id := fmt.Sprintf("task-%d", len(f.submitted))
	f.tasks[id] = &Task{ID: id, State: "running"}
	return id, nil
}

func (f *fakeMF) Show(_ context.Context, id string) (*Task, error) { return f.tasks[id], nil }

// finish writes a results.jsonl for a task: the first item wrong, the rest ok.
func (f *fakeMF) finish(id, dir, verdict string, names []string) {
	p := filepath.Join(dir, id+"-results.jsonl")
	var b strings.Builder
	for i, n := range names {
		row := map[string]string{"item": "inputs/" + n, "_model": "local-big", "summary": "invented summary", "category": "personal", "importance": "3"}
		if i == 0 {
			row["_check"] = "wrong: invented reason"
		} else if i == 1 {
			row["_check"] = "ok"
		}
		line, _ := json.Marshal(row)
		b.Write(append(line, '\n'))
	}
	os.WriteFile(p, []byte(b.String()), 0o600)
	conf := 0.82
	*f.tasks[id] = Task{ID: id, State: "done", Verdict: verdict, Confidence: &conf, Artifacts: []string{p}}
}

func TestTickCycle(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		th := fmt.Sprintf("t%d", i)
		e.email(t, th, "Ada Example <ada@example.com>", day(2018, 1, 1+i), "Invented question "+th)
		e.email(t, th, "Me <"+owner+">", day(2018, 1, 2+i), strings.Repeat("Invented answer. ", 900))
	}
	mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
	tk := &Ticker{V: e.v, L: e.l, MF: mf, RequireManifest: true, Depth: 1} // one batch at a time, to follow each
	ctx := context.Background()

	// Without the local-only manifest nothing is sent.
	if _, err := tk.Tick(ctx); err == nil || len(mf.submitted) != 0 {
		t.Fatalf("tick without manifest: err=%v submitted=%d", err, len(mf.submitted))
	}
	os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)

	rep, err := tk.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.submitted) != 1 || rep.Next != "task-1" {
		t.Fatalf("first tick: %+v", rep)
	}
	s := mf.submitted[0]
	if s.Model != "local-big" || s.Rigor != "standard" || !strings.Contains(s.Schema, `"importance":"number"`) || s.Project != e.v.Root {
		t.Errorf("submission: %+v", s)
	}
	if len(mf.inputs[0]) != 5 {
		t.Errorf("want 5 units in the batch, got %v", mf.inputs[0])
	}

	// While the batch runs, a tick only waits.
	rep, _ = tk.Tick(ctx)
	if len(mf.submitted) != 1 || rep.Next != "task-1" || !strings.Contains(rep.Summary, "running") {
		t.Errorf("waiting tick: %+v", rep)
	}

	// Accepted batch: the wrong item is redone, the others (checked ok or not sampled) are kept.
	mf.finish("task-1", t.TempDir(), "accepted", mf.inputs[0])
	rep, err = tk.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var derivs int
	e.l.DB.QueryRow(`SELECT count(*) FROM derivations WHERE prompt_version = 'email-long/v2' OR prompt_version = 'email-conversation/v2'`).Scan(&derivs)
	if derivs != 4 {
		t.Errorf("want 4 derivations, got %d (%+v)", derivs, rep)
	}
	var content string
	e.l.DB.QueryRow(`SELECT content FROM derivations LIMIT 1`).Scan(&content)
	if strings.Contains(content, "invented reason") || !strings.Contains(content, `"_mf_task":"task-1"`) {
		t.Errorf("derivation content: %s", content)
	}
	// The redo goes out alone, with the stricter check.
	if len(mf.submitted) != 2 || mf.submitted[1].Rigor != "thorough" || len(mf.inputs[1]) != 1 {
		t.Fatalf("retry batch: %d submitted, %+v", len(mf.submitted), mf.submitted[len(mf.submitted)-1])
	}
	if !strings.Contains(rep.Summary, "4 done, 1 to redo") {
		t.Errorf("summary: %s", rep.Summary)
	}

	// A cancelled batch puts its units back; after MaxAttempts they are parked.
	for i := 0; i < MaxAttempts; i++ {
		id := fmt.Sprintf("task-%d", len(mf.submitted))
		mf.tasks[id].State = "cancelled"
		tk.Tick(ctx)
	}
	var parked int
	e.l.DB.QueryRow(`SELECT count(*) FROM work_units WHERE state = 'parked'`).Scan(&parked)
	if parked != 1 {
		t.Errorf("want 1 parked unit, got %d", parked)
	}

	// Reports never carry content.
	for _, secret := range []string{"Invented", "Ada", "example.com"} {
		if strings.Contains(rep.Summary, secret) {
			t.Errorf("report leaks %q: %s", secret, rep.Summary)
		}
	}
}

// The user is marked in a rendered thread and left out of its people, so
// a model doesn't list the user as one of the people involved.
func TestRenderMarksTheUser(t *testing.T) {
	e := newEnv(t)
	var ids []int64
	for i, from := range []string{"Ada Example <ada@example.com>", "Owner Person <OWNER@example.org>"} {
		meta, _ := json.Marshal(map[string]any{"from": from})
		r, err := e.l.DB.Exec(`INSERT INTO items(export_id, provider, kind, external_id, ts, title, body, people, thread_key, meta)
			VALUES (1, 'gmail', 'email', ?, ?, 'Invented subject', 'hello', ?, 't', ?)`,
			fmt.Sprintf("r%d@example.com", i), day(2020, 1, i+1).Format(time.RFC3339),
			`["Ada Example <ada@example.com>", "Owner Person <owner@example.org>"]`, string(meta))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := r.LastInsertId()
		ids = append(ids, id)
	}
	tk := &Ticker{V: e.v, L: e.l}
	text, err := tk.renderUnit(context.Background(), pendingUnit{ID: 1, Key: "thread:t", Recipe: "email-conversation", ItemIDs: ids}, 4000)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Other people: Ada Example <ada@example.com>\n") {
		t.Errorf("people line should list only Ada:\n%s", text)
	}
	if !strings.Contains(text, "the user") || strings.Contains(text, "Owner Person") {
		t.Errorf("the user's messages should be marked, not named:\n%s", text)
	}
}

// Mail planned before the pilot's summaries arrived: the next plan takes
// those queued units back out instead of redoing the pilot's work.
func TestPlanWithdrawsUnitsSummarizedSince(t *testing.T) {
	e := newEnv(t)
	e.email(t, "early", "Ada Example <ada@example.com>", day(2015, 1, 1), "invented")
	e.email(t, "early", "Me <"+owner+">", day(2015, 1, 2), "invented reply")
	e.email(t, "other", "Bo Sample <bo@example.com>", day(2015, 2, 1), "invented")
	ctx := context.Background()
	if _, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}}); err != nil {
		t.Fatal(err)
	}
	if u := unitsByKey(t, e.l); u["thread:early"] == "" {
		t.Fatalf("units: %v", u)
	}
	e.l.DB.Exec(`INSERT INTO derivations(target_key, kind, model, prompt_version, content, created_at) VALUES ('thread:early', 'summary', 'm', 'pilot-v1', '{}', 'now')`)
	dry, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}, DryRun: true})
	if err != nil || dry.Withdrawn != 1 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	if u := unitsByKey(t, e.l); u["thread:early"] == "" {
		t.Fatal("a dry run must not change the queue")
	}
	st, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}})
	if err != nil || st.Withdrawn != 1 {
		t.Fatalf("plan: %+v %v", st, err)
	}
	u := unitsByKey(t, e.l)
	if u["thread:early"] != "" || u["thread:other"] == "" {
		t.Errorf("want only the summarized thread withdrawn: %v", u)
	}
}

func TestSkippedRecipesWait(t *testing.T) {
	e := newEnv(t)
	e.email(t, "news", "Example News <news@example.com>", day(2019, 3, 1), "Invented newsletter.")
	e.email(t, "chat", "Ada Example <ada@example.com>", day(2019, 3, 2), "Invented question")
	e.email(t, "chat", "Me <"+owner+">", day(2019, 3, 3), "Invented answer")
	os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)
	mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
	ctx := context.Background()

	tk := &Ticker{V: e.v, L: e.l, MF: mf, Skip: []string{"email-conversation", "email-long"}}
	rep, err := tk.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.submitted) != 1 || !strings.Contains(mf.submitted[0].Title, "email-bulk") {
		t.Fatalf("only the bulk mail goes: %+v", mf.submitted)
	}
	if rep.Remaining != MaxAttempts {
		t.Errorf("remaining counts only what will be done (in attempts): %d", rep.Remaining)
	}
	var waiting int
	e.l.DB.QueryRow(`SELECT count(*) FROM work_units WHERE recipe = 'email-conversation' AND state = 'pending'`).Scan(&waiting)
	if waiting != 1 {
		t.Errorf("the skipped unit stays planned: %d", waiting)
	}
}

func TestRetriesAndFirstAttemptsTakeTurns(t *testing.T) {
	for _, c := range []struct {
		last, want string
	}{
		{"thorough", "email-bulk"},         // after a retry batch, a fresh unit goes
		{"standard", "email-conversation"}, // otherwise the retry, being first in line
	} {
		e := newEnv(t)
		e.email(t, "news", "Example News <news@example.com>", day(2019, 3, 1), "Invented newsletter.")
		e.email(t, "chat", "Ada Example <ada@example.com>", day(2019, 3, 2), "Invented question")
		e.email(t, "chat", "Me <"+owner+">", day(2019, 3, 3), "Invented answer")
		os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)
		ctx := context.Background()
		if _, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}}); err != nil {
			t.Fatal(err)
		}
		e.l.DB.Exec(`UPDATE work_units SET attempts = 1, priority = 100000 WHERE recipe = 'email-conversation'`)
		e.l.DB.Exec(`INSERT INTO work_batches(recipe, model, rigor, n_units, dir, submitted_at, state)
			VALUES ('email-conversation', 'm', ?, 1, '', '2019-01-01T00:00:00Z', 'collected')`, c.last)
		mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
		if _, err := (&Ticker{V: e.v, L: e.l, MF: mf}).Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if len(mf.submitted) == 0 || !strings.Contains(mf.submitted[0].Title, c.want) {
			t.Errorf("after a %s batch, %s goes next: %+v", c.last, c.want, mf.submitted)
		}
	}
}

func TestNoRecipeIsThoroughOnItsOwn(t *testing.T) {
	for name, r := range Recipes {
		if r.Rigor == "thorough" {
			t.Errorf("%s: thorough marks retries (lastWasRetry); give it another rigor", name)
		}
	}
}

// Two batches are kept at MachineFriends; the next tick waits on the
// oldest; a rejected batch still lowers the work left (in attempts), so a
// run of rejections never looks like a stuck chore.
func TestTwoInFlightAndRejectionsCountAsProgress(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 60; i++ {
		th := fmt.Sprintf("t%d", i)
		e.email(t, th, "Ada Example <ada@example.com>", day(2018, 1, 1+i%28), "Invented question "+th)
		e.email(t, th, "Me <"+owner+">", day(2018, 2, 1+i%28), "Invented answer "+th)
	}
	os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)
	ctx := context.Background()
	if _, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}}); err != nil {
		t.Fatal(err)
	}
	mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
	tk := &Ticker{V: e.v, L: e.l, MF: mf, RequireManifest: true}
	rep, err := tk.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.submitted) != InFlight || rep.Next != "task-1" {
		t.Fatalf("first tick: %d submitted, next %q", len(mf.submitted), rep.Next)
	}
	before := rep.Remaining

	// The first batch is rejected outright: nothing done, every unit back.
	mf.tasks["task-1"] = &Task{ID: "task-1", State: "done", Verdict: "rejected"}
	rep, err = tk.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.submitted) != InFlight+1 || rep.Next != "task-2" {
		t.Fatalf("second tick: %d submitted, next %q (want the older running batch)", len(mf.submitted), rep.Next)
	}
	if rep.Remaining >= before {
		t.Errorf("a rejected batch left the work left at %d (was %d)", rep.Remaining, before)
	}
	if rep.Progress != nil && !*rep.Progress {
		t.Error("a collected batch reported no progress")
	}
}

func TestRecipesTakeTurns(t *testing.T) {
	for _, c := range []struct {
		turns     []string
		lastBatch string // recipe of the latest first-attempt batch
		want, why string
	}{
		{nil, "email-conversation", "email-conversation", "without take_turns, priority decides"},
		{[]string{"email-conversation", "email-bulk"}, "email-conversation", "email-bulk", "the other recipe's turn"},
		{[]string{"email-conversation", "email-bulk"}, "email-bulk", "email-conversation", "and back"},
		{[]string{"email-conversation", "email-bulk"}, "", "email-bulk", "one that never had a batch goes first"},
	} {
		e := newEnv(t)
		e.email(t, "news", "Example News <news@example.com>", day(2019, 3, 1), "Invented newsletter.")
		e.email(t, "chat", "Ada Example <ada@example.com>", day(2019, 3, 2), "Invented question")
		e.email(t, "chat", "Me <"+owner+">", day(2019, 3, 3), "Invented answer")
		os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)
		ctx := context.Background()
		if _, err := Plan(ctx, e.l, PlanOptions{OwnerEmails: []string{owner}}); err != nil {
			t.Fatal(err)
		}
		e.l.DB.Exec(`UPDATE work_units SET priority = 100000 WHERE recipe = 'email-conversation'`)
		if c.lastBatch == "" {
			// only the other one had a batch
			e.l.DB.Exec(`INSERT INTO work_batches(recipe, model, rigor, n_units, dir, submitted_at, state)
				VALUES ('email-conversation', 'm', 'standard', 1, '', '2019-01-01T00:00:00Z', 'collected')`)
		} else {
			e.l.DB.Exec(`INSERT INTO work_batches(recipe, model, rigor, n_units, dir, submitted_at, state)
				VALUES (?, 'm', 'standard', 1, '', '2019-01-01T00:00:00Z', 'collected')`, c.lastBatch)
		}
		mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
		if _, err := (&Ticker{V: e.v, L: e.l, MF: mf, Turns: c.turns}).Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if len(mf.submitted) == 0 || !strings.Contains(mf.submitted[0].Title, c.want+"/") {
			titles := []string{}
			for _, s := range mf.submitted {
				titles = append(titles, s.Title)
			}
			t.Errorf("%s: want %s first, submitted %v", c.why, c.want, titles)
		}
	}
}
