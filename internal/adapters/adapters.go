// Package adapters turns provider exports into ledger records.
//
// An adapter recognises a file (Detect) and streams records out of it
// (Extract). Adapters never write to the ledger themselves and never print
// content: they hand records to the ingester through emit.
package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Item is one thing in a life: an email, an activity, a photo, a document.
type Item struct {
	Provider    string // set when it differs from the adapter's (a Takeout zip yields gmail, chrome, ... items)
	Kind        string
	ExternalID  string // unique within the provider; the dedupe key across exports
	Time        time.Time
	TimeEnd     time.Time
	Title       string
	Body        string
	People      []string
	Place       string
	Locator     string // where in the raw file: "offset:123", "zip:path#row=4"
	ThreadKey   string
	AltKey      string
	Sensitivity string
	Meta        map[string]any
}

// Derivation is something a model produced, imported from a file.
type Derivation struct {
	TargetKey     string // e.g. "thread:<key>"; matched against items' thread/alt keys
	Kind          string // summary, caption, transcript, label
	Model         string
	PromptVersion string
	Content       string // JSON
	Confidence    *float64
}

// Record is what an adapter emits: an item or a derivation.
type Record struct {
	Item  *Item
	Deriv *Derivation
}

// Probe is what Detect gets to look at without reading the whole file.
type Probe struct {
	Path     string
	Name     string   // base name, lower case
	Head     []byte   // first 64 KiB
	ZipNames []string // entry names, if the file is a zip
	DirNames []string // file paths (slash-separated, relative), if it is a folder
	IsDir    bool
}

// DirAdapters can read an unpacked export folder; others see single files only.
var DirAdapters = map[string]bool{"google-takeout": true}

type Adapter interface {
	Name() string
	Provider() string
	Detect(p *Probe) bool
	Extract(ctx context.Context, path string, emit func(Record) error) error
}

// ErrNoExtractor means the file is recognised and kept, but nothing reads it yet.
var ErrNoExtractor = errors.New("recognised, no extractor yet")

// Registry is checked in order; the first adapter whose Detect says yes wins.
var Registry = []Adapter{
	PilotSummaries{},
	GmailMbox{},
	Strava{},
	Takeout{},
	Documents{},
	Archive{}, // any other zip: unpacked, each file read as if dropped loose
	storeOnly{name: "unknown", provider: "unknown", detect: func(*Probe) bool { return true }},
}

// Detect returns the adapter for path.
func Detect(path string) (Adapter, error) {
	p, err := NewProbe(path)
	if err != nil {
		return nil, err
	}
	for _, a := range Registry {
		if p.IsDir && !DirAdapters[a.Name()] {
			continue
		}
		if a.Detect(p) {
			return a, nil
		}
	}
	return nil, errors.New("no adapter")
}

func NewProbe(path string) (*Probe, error) {
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		p := &Probe{Path: path, Name: strings.ToLower(filepath.Base(path)), IsDir: true}
		err := filepath.WalkDir(path, func(q string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(path, q)
			p.DirNames = append(p.DirNames, filepath.ToSlash(rel))
			return nil
		})
		return p, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, 64<<10)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	p := &Probe{Path: path, Name: strings.ToLower(filepath.Base(path)), Head: head[:n]}
	if bytes.HasPrefix(p.Head, []byte("PK\x03\x04")) {
		if zr, err := zip.OpenReader(path); err == nil {
			for _, zf := range zr.File {
				p.ZipNames = append(p.ZipNames, zf.Name)
			}
			zr.Close()
		}
	}
	return p, nil
}

func anyPrefix(names []string, prefix string) bool {
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// storeOnly recognises a kind of file and keeps it in raw/ until an
// extractor for it exists. `muninn reprocess` will pick it up later.
type storeOnly struct {
	name, provider string
	detect         func(*Probe) bool
}

func (s storeOnly) Name() string         { return s.name }
func (s storeOnly) Provider() string     { return s.provider }
func (s storeOnly) Detect(p *Probe) bool { return s.detect(p) }
func (s storeOnly) Extract(context.Context, string, func(Record) error) error {
	return ErrNoExtractor
}
