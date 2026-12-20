package adapters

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
)

// zipOf builds a zip from name → contents, in the given order.
func zipOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		f, err := w.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(e[1]))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zipItems(t *testing.T, a Adapter, path string) []*Item {
	t.Helper()
	var items []*Item
	if err := a.Extract(context.Background(), path, func(r Record) error {
		if r.Item != nil {
			items = append(items, r.Item)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return items
}

// An invented assistant-chat export: a list of conversations, one of them
// far longer than a slice.
func inventedChats(n int) string {
	var convs []map[string]any
	for i := 0; i < n; i++ {
		msgs := []map[string]string{
			{"sender": "human", "text": fmt.Sprintf("Question %d about planting tomatoes", i), "created_at": "2025-03-0" + fmt.Sprint(1+i%9) + "T10:00:00Z"},
			{"sender": "assistant", "text": "Invented answer about soil and sun."},
		}
		if i == 3 {
			for j := 0; j < 400; j++ {
				msgs = append(msgs, map[string]string{"sender": "human", "text": fmt.Sprintf("long chat line %d about an invented garden shed", j)})
			}
		}
		convs = append(convs, map[string]any{"uuid": fmt.Sprintf("conv-%d", i), "name": fmt.Sprintf("Chat %d", i), "chat_messages": msgs})
	}
	b, _ := json.Marshal(convs)
	return string(b)
}

func TestArchive(t *testing.T) {
	dir := t.TempDir()
	letter := "Example Council\nLetter dated 2021-04-01\nDear Test Owner, your invented permit is approved."
	var csvRows strings.Builder
	csvRows.WriteString("date,steps,resting_hr\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&csvRows, "2024-01-%02d,%d,%d\n", 1+i%28, 9000+i, 50+i%7)
	}
	pages := zipOf(t, [2]string{"Index/Document.iwa", "\x00\x01binary"}, [2]string{"preview.jpg", "\xff\xd8\xff invented preview"},
		[2]string{"QuickLook/Thumbnail.jpg", "\xff\xd8\xff thumb"})
	inner := zipOf(t, [2]string{"wellness/daily.csv", csvRows.String()}, [2]string{"form.pages", string(pages)})
	outer := zipOf(t,
		[2]string{"letters/letter.txt", letter},
		[2]string{"photos/IMG_20190612_143310.jpg", "\xff\xd8\xff invented jpeg"},
		[2]string{"conversations.json", inventedChats(40)},
		[2]string{"tiny.json", `{"theme":"dark"}`},
		[2]string{"device/2023-05-01-ride.fit", "\x0e\x10binaryfit"},
		[2]string{"__MACOSX/letters/._letter.txt", "junk"},
		[2]string{".DS_Store", "junk"},
		[2]string{"more/inner.zip", string(inner)},
	)
	p := filepath.Join(dir, "export.zip")
	os.WriteFile(p, outer, 0o600)
	loose := filepath.Join(dir, "letter.txt")
	os.WriteFile(loose, []byte(letter), 0o600)

	a, err := Detect(p)
	if err != nil || a.Name() != "archive" {
		t.Fatalf("detect: %v %v", a, err)
	}
	items := zipItems(t, a, p)
	byKind := map[string][]*Item{}
	for _, it := range items {
		byKind[it.Kind] = append(byKind[it.Kind], it)
		if strings.Contains(it.Locator, "__MACOSX") || it.Title == ".DS_Store" {
			t.Errorf("junk entry read: %s", it.Locator)
		}
	}

	// The letter is the same item zipped or loose.
	looseItems := zipItems(t, Documents{}, loose)
	var zipped *Item
	for _, it := range byKind["document"] {
		if it.Title == "letter.txt" {
			zipped = it
		}
	}
	if zipped == nil || zipped.ExternalID != looseItems[0].ExternalID || zipped.Locator != "zip:letters/letter.txt" {
		t.Fatalf("zipped letter: %+v", zipped)
	}

	// The photo takes its date from its name; the Pages file gives only its preview.
	var photo, preview *Item
	for _, it := range byKind["image"] {
		switch it.Title {
		case "IMG_20190612_143310.jpg":
			photo = it
		case "preview.jpg":
			preview = it
		}
	}
	if photo == nil || photo.Time.Year() != 2019 {
		t.Errorf("photo: %+v", photo)
	}
	if preview == nil || preview.Locator != "zip:more/inner.zip!/form.pages!/preview.jpg" || len(byKind["image"]) != 2 {
		t.Errorf("pages preview: %+v (%d images)", preview, len(byKind["image"]))
	}

	// The .fit file is kept, not read, with its name's date.
	if f := byKind["file"]; len(f) != 1 || f[0].Time.Year() != 2023 || f[0].Body != "" {
		t.Errorf("binary: %+v", f)
	}
	// A tiny data file is just a document.
	found := false
	for _, it := range byKind["document"] {
		found = found || it.Title == "tiny.json"
	}
	if !found {
		t.Error("tiny.json should be a document")
	}

	// Big data files become slices: every slice fits, every record is somewhere,
	// the long chat is cut into parts, and CSV slices repeat the header.
	chats, csvParts, parts := 0, 0, 0
	seen := map[string]bool{}
	for _, it := range byKind["records"] {
		if len(it.Body) > SliceChars {
			t.Errorf("slice too big: %d", len(it.Body))
		}
		if seen[it.ExternalID] {
			t.Errorf("duplicate slice id")
		}
		seen[it.ExternalID] = true
		switch {
		case strings.HasPrefix(it.Title, "conversations.json"):
			chats += strings.Count(it.Body, `"uuid":"conv-`)
			if it.Meta["partial_record"] == true {
				parts++
			}
		case strings.HasPrefix(it.Title, "daily.csv"):
			csvParts++
			if !strings.HasPrefix(it.Body, "date,steps,resting_hr\n") {
				t.Errorf("csv slice without header")
			}
		}
	}
	if chats != 40 || parts < 2 {
		t.Errorf("chat slices: %d conversations seen, %d partial parts", chats, parts)
	}
	if csvParts < 2 {
		t.Errorf("csv slices: %d", csvParts)
	}
	if strings.Count(strings.Join(func() []string {
		var s []string
		for _, it := range byKind["records"] {
			if strings.HasPrefix(it.Title, "daily.csv") {
				s = append(s, it.Body)
			}
		}
		return s
	}(), "\n"), "\n2024-01-") != 600 {
		t.Error("csv rows lost or doubled")
	}

	// A file inside a zip inside a zip can be opened again from its locator.
	got, done, err := Materialize(p, preview.Locator)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if b, _ := os.ReadFile(got); string(b) != "\xff\xd8\xff invented preview" || LocatedName(p, preview.Locator) != "preview.jpg" {
		t.Errorf("materialize: %q", b)
	}
	if same, _, _ := Materialize(loose, "file"); same != loose {
		t.Errorf("loose file should be itself")
	}
}

func TestRecordsShapes(t *testing.T) {
	dir := t.TempDir()
	var events []string
	for i := 0; i < 300; i++ {
		events = append(events, fmt.Sprintf(`{"t":"2022-02-%02d","what":"invented event %d"}`, 1+i%28, i))
	}
	// An object holding lists and plain fields, wrapped in a one-element list.
	obj := `[{"user":{"id":"u1","locale":"en"},"events":[` + strings.Join(events, ",") + `],"version":3}]`
	p := filepath.Join(dir, "account.json")
	os.WriteFile(p, []byte(obj), 0o600)
	items := zipItems(t, Documents{}, p)
	n, rest := 0, 0
	for _, it := range items {
		if it.Kind != "records" {
			t.Fatalf("kind %s", it.Kind)
		}
		n += strings.Count(it.Body, "events: {")
		if strings.Contains(it.Body, `"version":3`) {
			rest++
		}
	}
	if n != 300 || rest != 1 {
		t.Errorf("object records: %d events, %d rest", n, rest)
	}

	// JSON Lines saved as .json still splits.
	jl := filepath.Join(dir, "log.json")
	os.WriteFile(jl, []byte(strings.Join(events, "\n")), 0o600)
	items = zipItems(t, Documents{}, jl)
	n = 0
	for _, it := range items {
		n += strings.Count(it.Body, `"what":`)
	}
	if len(items) < 2 || n != 300 {
		t.Errorf("json lines: %d slices, %d records", len(items), n)
	}
}

func TestHTMLText(t *testing.T) {
	got := htmlText(`<html><head><title>x</title><style>p{}</style></head><body><h1>Invented &amp; Co</h1><p>Line one<br>line two</p>` +
		`<script>var secret=1</script><table><tr><td>a</td><td>b</td></tr></table></body></html>`)
	if strings.Contains(got, "secret") || strings.Contains(got, "p{}") || !strings.Contains(got, "Invented & Co") ||
		!strings.Contains(got, "Line one\nline two") {
		t.Errorf("html text: %q", got)
	}
}
