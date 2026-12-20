package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An unpacked Takeout folder dropped in the inbox is one export; its raw
// folder can move to another drive listed in raw_roots and still be found.
func TestFolderExportAndRawRoots(t *testing.T) {
	dir := t.TempDir()
	vp := filepath.Join(dir, "v")
	run(t, "init", "--vault", vp)
	files := map[string]string{
		"Takeout/Chrome/History.json":                              `{"Browser History": [{"title": "SECRET-PAGE", "url": "https://secret.example.com/", "time_usec": 1500000000000000}]}`,
		"Takeout/Google Photos/Photos from 2016/IMG_0001.jpg.json": `{"title": "IMG_0001.jpg", "photoTakenTime": {"timestamp": "1464000000"}}`,
		"Takeout/Google Photos/Photos from 2016/IMG_0001.jpg":      "notajpeg",
		"Takeout/Calendar/Secret.ics":                              "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:e1@example.com\r\nSUMMARY:SECRET EVENT\r\nDTSTART:20190301T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
		"Secret Loose Video.mp4":                                   "x",
	}
	export := filepath.Join(vp, "inbox", "takeout_secret_name")
	for name, body := range files {
		p := filepath.Join(export, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(p, []byte(body), 0o644)
	}
	// A plain folder of files is still walked file by file.
	os.MkdirAll(filepath.Join(vp, "inbox", "misc"), 0o755)
	os.WriteFile(filepath.Join(vp, "inbox", "misc", "note.txt"), []byte("SECRET NOTE"), 0o644)

	inbox := run(t, "inbox", "--vault", vp)
	if !strings.Contains(inbox, "folder, 5 files") || !strings.Contains(inbox, "google-takeout") || !strings.Contains(inbox, "note.txt") {
		t.Fatalf("inbox:\n%s", inbox)
	}
	out := run(t, "ingest", "--vault", vp, "--pulled", "2026-06-15")
	for _, s := range []string{"SECRET", "Secret"} {
		if strings.Contains(out+inbox, s) {
			t.Fatalf("leak %q:\n%s%s", s, inbox, out)
		}
	}
	srcs := run(t, "sources", "--vault", vp)
	if !strings.Contains(srcs, "2016–2019  3 items") { // chrome visit, photo, calendar event
		t.Errorf("sources:\n%s", srcs)
	}
	raw := run(t, "raw", "--vault", vp, "--verify")
	if !strings.Contains(raw, "ok (5 files)") || !strings.Contains(raw, "vault") {
		t.Fatalf("raw:\n%s", raw)
	}

	// Move the Takeout's raw folder to an "external drive" and point raw_roots at it.
	matches, _ := filepath.Glob(filepath.Join(vp, "raw", "google", "2026-06-15-*"))
	if len(matches) != 1 {
		t.Fatalf("raw dirs: %v", matches)
	}
	ext := filepath.Join(dir, "external")
	dst := filepath.Join(ext, "google", filepath.Base(matches[0]))
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Rename(matches[0], dst); err != nil {
		t.Fatal(err)
	}
	if raw := run(t, "raw", "--vault", vp); !strings.Contains(raw, "missing") {
		t.Fatalf("want missing before raw_roots:\n%s", raw)
	}
	cfg := filepath.Join(vp, "config.toml")
	b, _ := os.ReadFile(cfg)
	b = []byte(strings.Replace(string(b), "[engine]", "raw_roots = [\""+ext+"\"]\n\n[engine]", 1))
	os.WriteFile(cfg, b, 0o600)
	raw = run(t, "raw", "--vault", vp, "--verify")
	if !strings.Contains(raw, "external: "+ext) || !strings.Contains(raw, "ok (5 files)") || strings.Contains(raw, "missing") {
		t.Fatalf("raw after move:\n%s", raw)
	}
	// Readers still work from the external copy.
	run(t, "reprocess", "--vault", vp, "--all")
}
