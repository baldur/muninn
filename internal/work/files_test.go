package work

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baldur/muninn/internal/ingest"
)

func TestDocumentFlow(t *testing.T) {
	e := newEnv(t)
	fin := t.TempDir()
	os.MkdirAll(filepath.Join(fin, "inbox"), 0o700)
	e.v.Config.FinHome = fin
	e.v.Config.FinHandoff = true

	// An invented payslip and an invented photo, dropped in the inbox.
	os.WriteFile(filepath.Join(e.v.Inbox(), "payslip-may.txt"),
		[]byte("Example Employer Ltd\nPayslip for May 2019\nPay date 2019-05-31\nNet pay 1,234.00 GBP\nEmployee: Test Owner"), 0o600)
	os.WriteFile(filepath.Join(e.v.Inbox(), "photo.jpg"), []byte("\xff\xd8\xff invented jpeg"), 0o600)
	if _, err := ingest.Ingest(context.Background(), e.v, e.l, ingest.Options{}); err != nil {
		t.Fatal(err)
	}

	st, err := Plan(context.Background(), e.l, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if st.ByRecipe["document-classify"] != 1 || st.ByRecipe["image-describe"] != 1 {
		t.Fatalf("plan: %+v", st)
	}

	os.WriteFile(e.v.Path(".machinefriends.json"), []byte(`{"cloud": "never"}`), 0o600)
	mf := &fakeMF{t: t, caps: testCaps(), tasks: map[string]*Task{}}
	tk := &Ticker{V: e.v, L: e.l, MF: mf, RequireManifest: true, Depth: 1} // one batch at a time, to follow each
	ctx := context.Background()

	// Documents outrank images.
	if _, err := tk.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(mf.submitted) != 1 || !strings.Contains(mf.submitted[0].Title, "document-classify") || mf.submitted[0].Model != "local-big" {
		t.Fatalf("first batch: %+v", mf.submitted)
	}
	if len(mf.inputs[0]) != 1 || !strings.HasSuffix(mf.inputs[0][0], ".txt") {
		t.Fatalf("inputs: %v", mf.inputs[0])
	}

	// The model says: a payslip from 31 May 2019.
	res := filepath.Join(t.TempDir(), "results.jsonl")
	row, _ := json.Marshal(map[string]string{"item": mf.inputs[0][0], "_model": "local-big", "_check": "ok",
		"doc_type": "payslip", "date": "2019-05-31", "finance": "yes", "sensitivity": "finance",
		"organisation": "Example Employer", "amount": "1234.00 GBP", "summary": "invented"})
	os.WriteFile(res, append(row, '\n'), 0o600)
	conf := 0.9
	mf.tasks["task-1"] = &Task{ID: "task-1", State: "done", Verdict: "accepted", Confidence: &conf, Artifacts: []string{res}}

	rep, err := tk.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rep.Summary, "1 documents handed to fin") {
		t.Errorf("summary: %s", rep.Summary)
	}
	var year int
	var sens string
	e.l.DB.QueryRow(`SELECT coalesce(year, 0), sensitivity FROM items WHERE kind = 'document'`).Scan(&year, &sens)
	if year != 2019 || sens != "finance" {
		t.Errorf("document item: year %d, sensitivity %q", year, sens)
	}
	if _, err := os.Stat(filepath.Join(fin, "inbox", "payslip-may.txt")); err != nil {
		t.Errorf("payslip not copied to fin's inbox: %v", err)
	}
	// The image went out next, to the fast vision model, as an image.
	if len(mf.submitted) != 2 || mf.submitted[1].Model != "local-gemma" || !strings.HasSuffix(mf.inputs[1][0], ".jpg") {
		t.Errorf("image batch: %+v %v", mf.submitted[len(mf.submitted)-1], mf.inputs)
	}
}

// Handing files to another tool must be switched on explicitly, per vault:
// no default path, no environment fallback.
func TestFinHandoffNeedsExplicitConfig(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, "finance", "inbox"), 0o700)
	t.Setenv("FIN_"+"HOME", filepath.Join(home, "finance"))
	if FinInbox(e.v) != "" {
		t.Error("no fin_home in config: no inbox, whatever the defaults or environment say")
	}
	e.v.Config.FinHome = filepath.Join(home, "finance")
	if FinInbox(e.v) == "" {
		t.Error("an explicit fin_home should resolve")
	}
	tx, _ := e.l.DB.Begin()
	defer tx.Rollback()
	if handed, _ := handOffToFin(context.Background(), tx, e.v, 1); handed {
		t.Error("fin_handoff is false: nothing may be copied")
	}
}

func TestHeadTail(t *testing.T) {
	body := "START " + strings.Repeat("middle ", 3000) + " END"
	out := headTail("H\n", body, 2000)
	if len(out) > 2000 || !strings.Contains(out, "START") || !strings.HasSuffix(out, "END") || !strings.Contains(out, "left out") {
		t.Errorf("len %d", len(out))
	}
}

// A zip nobody has a reader for: its files are read one by one, data files
// are sliced for records-describe, images inside the zip still reach the
// vision model as images, and a slice's dates come back onto its item.
func TestZipFlow(t *testing.T) {
	e := newEnv(t)
	var chats []string
	for i := 0; i < 120; i++ {
		chats = append(chats, fmt.Sprintf(`{"uuid":"c%d","name":"Invented chat %d","messages":[{"text":"invented question about bread %d"}]}`, i, i, i))
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range [][2]string{
		{"export/letter.txt", "Example Bank\nStatement for March 2020\nInvented account summary for Test Owner."},
		{"export/media/photo.jpg", "\xff\xd8\xff invented jpeg"},
		{"export/conversations.json", "[" + strings.Join(chats, ",") + "]"},
	} {
		fw, _ := w.Create(f[0])
		fw.Write([]byte(f[1]))
	}
	w.Close()
	os.WriteFile(filepath.Join(e.v.Inbox(), "some-service-export.zip"), b.Bytes(), 0o600)
	res, err := ingest.Ingest(context.Background(), e.v, e.l, ingest.Options{})
	if err != nil || len(res) != 1 || res[0].Adapter != "archive" || res[0].Status != "ingested" {
		t.Fatalf("ingest: %+v %v", res, err)
	}
	st, err := Plan(context.Background(), e.l, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if st.ByRecipe["document-classify"] != 1 || st.ByRecipe["image-describe"] != 1 || st.ByRecipe["records-describe"] < 2 {
		t.Fatalf("plan: %+v", st.ByRecipe)
	}

	tk := &Ticker{V: e.v, L: e.l}
	ctx := context.Background()
	unit := func(prefix string) pendingUnit {
		var u pendingUnit
		var ids string
		e.l.DB.QueryRow(`SELECT id, unit_key, recipe, item_ids FROM work_units WHERE unit_key LIKE ? ORDER BY id LIMIT 1`, prefix+"%").
			Scan(&u.ID, &u.Key, &u.Recipe, &ids)
		json.Unmarshal([]byte(ids), &u.ItemIDs)
		return u
	}
	ext, body, err := tk.render(ctx, unit("img:"), DefaultBudget)
	if err != nil || ext != ".jpg" || string(body) != "\xff\xd8\xff invented jpeg" {
		t.Fatalf("image from zip: %q %q %v", ext, body, err)
	}
	rec := unit("rec:")
	ext, body, err = tk.render(ctx, rec, DefaultBudget)
	if err != nil || ext != ".txt" || !strings.HasPrefix(string(body), "Data file slice: conversations.json (part 1)") ||
		!strings.Contains(string(body), `"uuid":"c0"`) || len(body) > DefaultBudget {
		t.Fatalf("records slice: %v %.120q", err, body)
	}

	tx, _ := e.l.DB.Begin()
	afterCollect(ctx, tx, e.v, "records-describe", rec.Key, map[string]any{"what": "conversation", "date": "2024-05-02", "date_end": "2024-06-30"})
	tx.Commit()
	var ts, tsEnd string
	e.l.DB.QueryRow(`SELECT ts, ts_end FROM items WHERE id = ?`, rec.ItemIDs[0]).Scan(&ts, &tsEnd)
	if !strings.HasPrefix(ts, "2024-05-02") || !strings.HasPrefix(tsEnd, "2024-06-30") {
		t.Errorf("slice dates: %q %q", ts, tsEnd)
	}
}

// Queued file units follow their recipe's priority when it changes.
func TestPlanFollowsRecipePriority(t *testing.T) {
	e := newEnv(t)
	os.WriteFile(filepath.Join(e.v.Inbox(), "note.txt"), []byte("An invented note about a garden, written by Test Owner in 2020."), 0o600)
	if _, err := ingest.Ingest(context.Background(), e.v, e.l, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Plan(context.Background(), e.l, PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	e.l.DB.Exec(`UPDATE work_units SET priority = 1 WHERE recipe = 'document-classify'`) // as if queued under an older priority
	st, err := Plan(context.Background(), e.l, PlanOptions{})
	if err != nil || st.Reprioritized != 1 {
		t.Fatalf("reprioritized %d, %v", st.Reprioritized, err)
	}
	var p int
	e.l.DB.QueryRow(`SELECT priority FROM work_units WHERE recipe = 'document-classify'`).Scan(&p)
	if p != UnitPriority("document-classify", 0) {
		t.Errorf("priority %d", p)
	}
}

func TestTidyFields(t *testing.T) {
	f := map[string]any{
		"people":   "Ann Example <ann@example.com>; Pat Owner; pat@example.org; Pat Owner <other@example.net>; Bo",
		"date":     "2024-05-02",
		"date_end": "2024-05-02",
	}
	tidyFields("email-conversation", f, newOwner("Pat Owner", []string{"pat@example.org", "Other@example.net"}))
	if got := f["people"]; got != "Ann Example <ann@example.com>; Bo" {
		t.Errorf("people = %q", got)
	}
	if got := f["date_end"]; got != "" {
		t.Errorf("date_end = %q, want empty", got)
	}
	g := map[string]any{"date": "2024-05-02", "date_end": "2024-06-01"}
	tidyFields("records-describe", g, newOwner("", nil))
	if g["date_end"] != "2024-06-01" {
		t.Errorf("date_end changed: %q", g["date_end"])
	}
}

func TestTheOwnerByAnyAddressOrSpellingOfTheirName(t *testing.T) {
	o := newOwner("Pát Øwner", []string{"pat@example.org"})
	for _, p := range []string{
		"pat@example.org", "PAT+shop@example.org", "Someone <pat+x@Example.org>",
		"Owner, Pat", "Pat Q Owner <pq@work.example.com>", "Pat Quincy Owner", "pat.owner@old-job.example.net",
		`"Owner, Pat" <powner@example.net>`, "pát øwner",
	} {
		if !o.is(p) {
			t.Errorf("%q should be the owner", p)
		}
	}
	for _, p := range []string{
		"Pat", "Pat Smith <pat@example.com>", "Ann Owner <ann@example.com>", "patowner@example.com", "", "Ann Example",
	} {
		if o.is(p) {
			t.Errorf("%q is not the owner", p)
		}
	}
	f := map[string]any{"people": "Owner, Pat; Ann Example <ann@example.com>; Pat Q Owner <pq@work.example.com>; pat+news@example.org"}
	tidyFields("email-conversation", f, o)
	if f["people"] != "Ann Example <ann@example.com>" {
		t.Errorf("people = %q", f["people"])
	}
	if newOwner("", nil).known() || newOwner("Pat", nil).is("Pat Smith") {
		t.Error("no owner, or a one-word name, matches nobody by name")
	}
}

// A recipe's priority decides the order between recipes: no thread score
// lifts a unit above a recipe ranked higher (the user's own long email
// conversations once outranked every document and data file).
func TestUnitPriorityBands(t *testing.T) {
	for a, ra := range Recipes {
		for b, rb := range Recipes {
			if ra.Priority > rb.Priority && UnitPriority(a, 0) <= UnitPriority(b, 1000) {
				t.Errorf("%s (lowest) does not outrank %s (highest)", a, b)
			}
		}
	}
	if UnitPriority("email-conversation", 20) >= UnitPriority("records-describe", 0) {
		t.Error("an email conversation outranks a data-file slice")
	}
}
