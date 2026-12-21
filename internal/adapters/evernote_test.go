package adapters

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An invented two-note notebook in ENEX form, as Evernote's export writes it.
func inventedENEX() string {
	img := []byte("\x89PNG invented image bytes")
	sum := md5.Sum(img)
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE en-export SYSTEM "http://xml.evernote.com/pub/evernote-export4.dtd">
<en-export export-date="20240101T120000Z" application="Evernote" version="10.0">
<note><title>Garden plan &amp; seeds</title>
<created>20190612T143310Z</created><updated>20200101T090000Z</updated>
<tag>garden</tag><tag>plans</tag>
<note-attributes><latitude>51.47</latitude><longitude>-0.97</longitude><source>mobile.android</source></note-attributes>
<content><![CDATA[<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE en-note SYSTEM "http://xml.evernote.com/pub/enml2.dtd">
<en-note><div>Invented tomatoes by the fence&nbsp;wall</div><div><en-todo checked="true"/>buy compost</div><div><en-todo/>fix shed</div>
<en-media hash="` + hex.EncodeToString(sum[:]) + `" type="image/png"/><en-crypt cipher="AES">c2VjcmV0</en-crypt></en-note>]]></content>
<resource><data encoding="base64">` + base64.StdEncoding.EncodeToString(img) + `</data><mime>image/png</mime>
<resource-attributes><file-name>sketch.png</file-name></resource-attributes></resource>
</note>
<note><title>Scan only</title><created>19700101T000000Z</created>
<content><![CDATA[<en-note><en-media hash="00ff" type="application/pdf"/></en-note>]]></content></note>
</en-export>`
}

func TestEvernote(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Home Notebook.enex")
	os.WriteFile(p, []byte(inventedENEX()), 0o600)
	a, err := Detect(p)
	if err != nil || a.Name() != "documents" {
		t.Fatalf("detect: %v %v", a, err)
	}
	items := zipItems(t, a, p)
	if len(items) != 2 {
		t.Fatalf("%d items", len(items))
	}
	n := items[0]
	if n.Provider != "evernote" || n.Kind != "note" || n.Title != "Garden plan & seeds" || n.Time.Year() != 2019 ||
		n.Place != "51.47,-0.97" || n.Meta["notebook"] != "Home Notebook" || n.Locator != "file#note=1" {
		t.Errorf("note: %+v", n)
	}
	for _, want := range []string{"Invented tomatoes by the fence wall", "[x] buy compost", "[ ] fix shed", "[attachment: sketch.png]", "[encrypted text]"} {
		if !strings.Contains(n.Body, want) {
			t.Errorf("body lacks %q: %q", want, n.Body)
		}
	}
	if strings.Contains(n.Body, "c2VjcmV0") || strings.Contains(n.Body, "DOCTYPE") {
		t.Errorf("body leaks markup: %q", n.Body)
	}
	if atts, _ := n.Meta["attachments"].([]map[string]any); len(atts) != 1 || atts[0]["name"] != "sketch.png" {
		t.Errorf("attachments: %v", n.Meta["attachments"])
	}
	// A placeholder date is no date; a note with nothing but an attachment is not sent to a model.
	if s := items[1]; !s.Time.IsZero() || s.Meta["empty"] != true {
		t.Errorf("scan-only note: %+v", s)
	}

	// The same notebook zipped: same notes, same ids.
	z := filepath.Join(dir, "evernote.zip")
	os.WriteFile(z, zipOf(t, [2]string{"export/Home Notebook.enex", inventedENEX()}), 0o600)
	zi := zipItems(t, Archive{}, z)
	if len(zi) != 2 || zi[0].ExternalID != n.ExternalID || zi[0].Locator != "zip:export/Home Notebook.enex#note=1" {
		t.Errorf("zipped: %+v", zi)
	}
}
