package adapters

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/baldur/muninn/internal/fixtures"
)

func TestStrava(t *testing.T) {
	path := filepath.Join(t.TempDir(), "export_12345.zip")
	fixtures.WriteZip(t, path, map[string]string{
		"activities.csv":         fixtures.StravaCSV,
		"profile.csv":            "Athlete ID\n1\n",
		"activities/1001.fit.gz": "x",
	})
	a, err := Detect(path)
	if err != nil || a.Name() != "strava" {
		t.Fatalf("detect: %v %v", a, err)
	}
	recs := extractAll(t, a, path)
	if len(recs) != 2 {
		t.Fatalf("want 2 activities, got %d", len(recs))
	}
	run := recs[0].Item
	if run.ExternalID != "1001" || run.Title != "Run: Morning Run" || run.Time.Format("2006-01-02") != "2026-06-15" {
		t.Errorf("run: %+v", run)
	}
	if run.Meta["distance"] != "5.2" {
		t.Errorf("first Distance column should win: %v", run.Meta["distance"])
	}
	if recs[1].Item.Body != "Windy, invented" {
		t.Errorf("description: %q", recs[1].Item.Body)
	}
}

func TestDetectFallbacks(t *testing.T) {
	dir := t.TempDir()
	takeout := filepath.Join(dir, "takeout-001.zip")
	fixtures.WriteZip(t, takeout, map[string]string{"Takeout/archive_browser.html": "<html></html>"})
	pdf := filepath.Join(dir, "letter.pdf")
	os.WriteFile(pdf, []byte("%PDF-1.4"), 0o600)
	odd := filepath.Join(dir, "mystery.bin")
	os.WriteFile(odd, []byte{1, 2, 3}, 0o600)
	for path, want := range map[string]string{takeout: "google-takeout", pdf: "documents", odd: "unknown"} {
		a, err := Detect(path)
		if err != nil || a.Name() != want {
			t.Errorf("%s: got %v, want %s", filepath.Base(path), a, want)
		}
	}
}
