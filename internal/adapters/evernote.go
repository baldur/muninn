package adapters

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

// Evernote notes from ENEX files (.enex), the format Evernote's own export
// and the open-source evernote-backup tool write: one file per notebook,
// each a list of <note> elements with title, dates, tags, place, the note
// body as ENML (XHTML) and attachments as base64 <resource>s.
//
// Built from Evernote's published ENEX format (evernote-export4.dtd), not
// from a real export.
//
// Each note becomes a "note" item (provider evernote) dated by its created
// time, its body turned into text (to-dos as [ ] / [x], attachments as
// [attachment: name]), its notebook taken from the file name. Attachments
// are listed in the item's meta (name, type, size, md5) but not yet read.
// A loose .enex, a folder of them or a zip of them all work: readFile
// sends .enex here wherever it turns up.

type enexNote struct {
	Title   string   `xml:"title"`
	Content string   `xml:"content"`
	Created string   `xml:"created"`
	Updated string   `xml:"updated"`
	Tags    []string `xml:"tag"`
	Attrs   struct {
		Lat       string `xml:"latitude"`
		Lon       string `xml:"longitude"`
		Source    string `xml:"source"`
		SourceURL string `xml:"source-url"`
	} `xml:"note-attributes"`
	Resources []struct {
		Data struct {
			Encoding string `xml:"encoding,attr"`
			Text     string `xml:",chardata"`
		} `xml:"data"`
		Mime  string `xml:"mime"`
		Attrs struct {
			FileName string `xml:"file-name"`
		} `xml:"resource-attributes"`
	} `xml:"resource"`
}

func parseENEXTime(s string) (time.Time, bool) {
	t, err := time.Parse("20060102T150405Z", strings.TrimSpace(s))
	if err != nil || !PlausibleTime(t) {
		return time.Time{}, false
	}
	return t, true
}

var (
	reTodoChecked = regexp.MustCompile(`(?i)<en-todo[^>]*checked="true"[^>]*/?>`)
	reTodo        = regexp.MustCompile(`(?i)<en-todo[^>]*/?>`)
	reCrypt       = regexp.MustCompile(`(?is)<en-crypt[^>]*>.*?</en-crypt>`)
	reMedia       = regexp.MustCompile(`(?i)<en-media[^>]*hash="([0-9a-f]+)"[^>]*/?>(</en-media>)?`)
	reXMLDecl     = regexp.MustCompile(`(?is)<\?xml.*?\?>|<!DOCTYPE[^>]*>`)
)

// enmlText turns a note body into text. names maps attachment md5 → name.
func enmlText(enml string, names map[string]string) string {
	s := reXMLDecl.ReplaceAllString(enml, "")
	s = reTodoChecked.ReplaceAllString(s, "[x] ")
	s = reTodo.ReplaceAllString(s, "[ ] ")
	s = reCrypt.ReplaceAllString(s, "[encrypted text]")
	s = reMedia.ReplaceAllStringFunc(s, func(m string) string {
		g := reMedia.FindStringSubmatch(m)
		if n := names[strings.ToLower(g[1])]; n != "" {
			return "\n[attachment: " + n + "]\n"
		}
		return "\n[attachment]\n"
	})
	return strings.TrimSpace(reBlankRuns.ReplaceAllString(htmlText(s), "\n\n"))
}

// readENEX emits one item per note in an ENEX file.
func readENEX(p, name, locator string, emit func(Record) error) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	notebook := strings.TrimSuffix(path.Base(name), path.Ext(name))
	d := xml.NewDecoder(f)
	d.Strict = false
	d.Entity = xml.HTMLEntity
	n := 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("enex: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "note" {
			continue
		}
		var note enexNote
		if err := d.DecodeElement(&note, &se); err != nil {
			return fmt.Errorf("enex note %d: %w", n+1, err)
		}
		n++
		if err := emit(Record{Item: enexItem(&note, notebook, fmt.Sprintf("%s#note=%d", locator, n))}); err != nil {
			return err
		}
	}
	return nil
}

func enexItem(note *enexNote, notebook, locator string) *Item {
	names := map[string]string{}
	var atts []map[string]any
	for i, r := range note.Resources {
		var size int
		var sum string
		if strings.EqualFold(r.Data.Encoding, "base64") || r.Data.Encoding == "" {
			if b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(r.Data.Text), "")); err == nil {
				size = len(b)
				h := md5.Sum(b)
				sum = hex.EncodeToString(h[:])
			}
		}
		fn := strings.TrimSpace(r.Attrs.FileName)
		if fn == "" {
			fn = fmt.Sprintf("attachment %d (%s)", i+1, r.Mime)
		}
		if sum != "" {
			names[sum] = fn
		}
		atts = append(atts, map[string]any{"name": fn, "mime": r.Mime, "size": size, "md5": sum})
	}
	body := enmlText(note.Content, names)
	title := strings.TrimSpace(note.Title)
	h := sha256.Sum256([]byte(title + "\x00" + note.Created + "\x00" + note.Content))
	it := &Item{
		Provider:   "evernote",
		Kind:       "note",
		ExternalID: "note:" + hex.EncodeToString(h[:16]),
		Title:      title,
		Body:       cutAt(body, maxDocText),
		Locator:    locator,
		Meta:       map[string]any{"format": "enex", "notebook": notebook},
	}
	if t, ok := parseENEXTime(note.Created); ok {
		it.Time = t
	}
	if t, ok := parseENEXTime(note.Updated); ok {
		it.Meta["updated"] = t.Format(time.RFC3339)
	}
	if len(note.Tags) > 0 {
		it.Meta["tags"] = note.Tags
	}
	if note.Attrs.Lat != "" && note.Attrs.Lon != "" {
		it.Place = strings.TrimSpace(note.Attrs.Lat) + "," + strings.TrimSpace(note.Attrs.Lon)
	}
	if note.Attrs.SourceURL != "" {
		it.Meta["source_url"] = note.Attrs.SourceURL
	}
	if note.Attrs.Source != "" {
		it.Meta["source"] = note.Attrs.Source
	}
	if len(atts) > 0 {
		it.Meta["attachments"] = atts
	}
	if len(strings.Fields(body)) < 2 {
		it.Meta["empty"] = true // nothing for a model to read (an attachment-only note)
	}
	return it
}
