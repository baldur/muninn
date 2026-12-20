package sniff

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baldur/muninn/internal/fixtures"
)

// Sniff output must describe structure and never leak values.
func TestSniffZipLeaksNothing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "export.zip")
	fixtures.WriteZip(t, p, map[string]string{
		"Takeout/Chrome/History.json": `{"Browser History": [{"title": "SECRET-TITLE", "url": "https://secret.example.com", "time_usec": 1}]}`,
		"Takeout/Contacts/ada@example.com.json": `{"names": {"Ada Secret": {"phone": "555-SECRET"}, "Bo Secret": {"phone": "555"}},
			"byDate": {"2019-06-03": 1, "2019-06-04": 2}}`,
		"Takeout/Google Photos/Secret Wedding Album/IMG_0001.jpg.json": `{"title": "IMG_0001.jpg", "photoTakenTime": {"timestamp": "1"}}`,
		"activities.csv":        "Activity ID,Activity Name,Distance\n1,SECRET RUN,5.2\n2,,10\n",
		"Takeout/Mail/All.mbox": "From x\nSubject: SECRET SUBJECT\nFrom: Secret <s@example.com>\nX-Gmail-Labels: Inbox\n\nSECRET BODY\n",
	})
	var out bytes.Buffer
	if err := File(&out, p, Options{}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"Browser History", "title", "time_usec", "number", `"Activity Name"`, "x-gmail-labels", "collapsed", "Takeout/Chrome"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, secret := range []string{"SECRET", "Secret", "secret", "ada@", "2019-06-03", "Wedding"} {
		if strings.Contains(s, secret) {
			t.Errorf("leaked %q in:\n%s", secret, s)
		}
	}
}

// An unpacked export is described like a zip, with personal top-level names hidden.
func TestSniffDirLeaksNothing(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"Takeout/Chrome/History.json":                       `{"Browser History": [{"title": "SECRET-TITLE", "time_usec": 1}]}`,
		"Takeout/Google Photos/Secret Wedding Album/a.json": `{"title": "IMG_1.jpg"}`,
		"Secret Holiday/clip.json":                          `{"k": "SECRET"}`,
		"Secret Birthday.mp4":                               "x",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	var out bytes.Buffer
	if err := File(&out, root, Options{}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"folder: 4 files", "Takeout/Chrome", "Browser History", ".mp4"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, secret := range []string{"SECRET", "Secret", "Wedding", "Holiday", "Birthday"} {
		if strings.Contains(s, secret) {
			t.Errorf("leaked %q in:\n%s", secret, s)
		}
	}
}
