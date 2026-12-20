package adapters

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Archive opens any zip no other reader claims (a folder of tax papers, a
// photo download, a service's data export) and reads every file inside it
// as if it had been dropped in the inbox on its own: PDFs, photos, videos,
// web pages and data files go through the same code as loose files (see
// readFile), so the same file arriving loose or zipped is one item.
// Zips inside zips are opened too. Files nothing can read (binary formats
// such as .fit) become "file" items: counted and kept, with a date when
// their name has one, waiting for a reader.
//
// Items keep the document provider and say where they came from in their
// locator, "zip:<path inside>" ("zip:a.zip!/b/c.pdf" for a zip in a zip),
// which OpenLocated follows.
type Archive struct{}

func (Archive) Name() string     { return "archive" }
func (Archive) Provider() string { return "documents" }

// notArchives are zip-based formats that are files in their own right.
var notArchives = map[string]bool{
	".xlsx": true, ".pptx": true, ".numbers": true, ".key": true, ".epub": true,
	".jar": true, ".apk": true, ".ipa": true, ".xpi": true, ".odp": true, ".ods": true,
}

func (Archive) Detect(p *Probe) bool {
	return !p.IsDir && len(p.ZipNames) > 0 && !notArchives[strings.ToLower(filepath.Ext(p.Name))]
}

const maxZipDepth = 3

func (Archive) Extract(ctx context.Context, p string, emit func(Record) error) error {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return err
	}
	defer zr.Close()
	tmp, err := os.MkdirTemp("", "muninn-zip-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	return walkZip(ctx, &zr.Reader, "", 0, isBundle(p), tmp, emit)
}

// A Pages document is a zip of binary pieces plus a picture of its first
// page; only the picture is read (as an image, which a vision model reads).
func isBundle(name string) bool { return strings.EqualFold(path.Ext(filepath.ToSlash(name)), ".pages") }

var bundlePreviews = map[string]bool{"preview.jpg": true, "QuickLook/Thumbnail.jpg": true}

func skipEntry(name string) bool {
	base := path.Base(name)
	return strings.HasPrefix(name, "__MACOSX/") || strings.Contains(name, "/__MACOSX/") ||
		base == ".DS_Store" || strings.HasPrefix(base, "._") || base == "Thumbs.db" || base == "desktop.ini"
}

func walkZip(ctx context.Context, zr *zip.Reader, prefix string, depth int, bundle bool, tmp string, emit func(Record) error) error {
	if bundle {
		for _, f := range zr.File { // the big preview when there is one, else the thumbnail
			if f.Name == "preview.jpg" {
				return readZipEntry(ctx, f, prefix, tmp, emit)
			}
		}
	}
	for _, f := range zr.File {
		if bundle {
			if bundlePreviews[f.Name] {
				return readZipEntry(ctx, f, prefix, tmp, emit)
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() || skipEntry(f.Name) {
			continue
		}
		name := prefix + f.Name
		ext := strings.ToLower(path.Ext(f.Name))
		if (ext == ".zip" || ext == ".pages") && depth < maxZipDepth {
			if err := nested(ctx, f, name, depth, tmp, emit); err != nil {
				return err
			}
			continue
		}
		if err := readZipEntry(ctx, f, prefix, tmp, emit); err != nil {
			return err
		}
	}
	return nil
}

func readZipEntry(ctx context.Context, f *zip.File, prefix, tmp string, emit func(Record) error) error {
	name := prefix + f.Name
	local, err := spill(f, tmp)
	if err != nil {
		return fmt.Errorf("unpacking an entry: %w", err)
	}
	defer os.Remove(local)
	if readable(f.Name) {
		return readFile(ctx, local, name, "zip:"+name, emit)
	}
	return unreadable(local, name, emit)
}

func nested(ctx context.Context, f *zip.File, name string, depth int, tmp string, emit func(Record) error) error {
	local, err := spill(f, tmp)
	if err != nil {
		return err
	}
	defer os.Remove(local)
	inner, err := zip.OpenReader(local)
	if err != nil { // not really a zip: keep it as a file
		return unreadable(local, name, emit)
	}
	defer inner.Close()
	return walkZip(ctx, &inner.Reader, name+"!/", depth+1, isBundle(name), tmp, emit)
}

// unreadable keeps a file nothing reads yet as a "file" item.
func unreadable(local, name string, emit func(Record) error) error {
	sum, size, err := fileSHA(local)
	if err != nil {
		return err
	}
	it := &Item{
		Kind:       "file",
		ExternalID: "sha:" + sum,
		Title:      path.Base(name),
		Locator:    "zip:" + name,
		Meta:       map[string]any{"format": "binary", "ext": strings.ToLower(path.Ext(name)), "size": size, "path": name},
	}
	nameDate(name, it)
	return emit(Record{Item: it})
}

// spill copies a zip entry to a temporary file that keeps the entry's base
// name, so tools that look at extensions (and names, for dates) still work.
func spill(f *zip.File, tmp string) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	dir, err := os.MkdirTemp(tmp, "e")
	if err != nil {
		return "", err
	}
	base := path.Base(f.Name)
	if base == "" || base == "." || base == "/" {
		base = "entry"
	}
	out := filepath.Join(dir, base)
	w, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(w, rc); err != nil {
		w.Close()
		return "", err
	}
	return out, w.Close()
}

// Materialize returns a path on disk holding the file an item's locator
// names inside raw: raw itself for "file" (or an empty locator), or a
// temporary copy of a zip entry. Call cleanup when done.
func Materialize(raw, locator string) (p string, cleanup func(), err error) {
	if i := strings.Index(locator, "#"); i >= 0 {
		locator = locator[:i]
	}
	if locator == "" || locator == "file" || !strings.HasPrefix(locator, "zip:") {
		return raw, func() {}, nil
	}
	tmp, err := os.MkdirTemp("", "muninn-item-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(tmp) }
	cur := raw
	for _, part := range strings.Split(strings.TrimPrefix(locator, "zip:"), "!/") {
		next, err := extractEntry(cur, part, tmp)
		if err != nil {
			cleanup()
			return "", nil, err
		}
		cur = next
	}
	return cur, cleanup, nil
}

// LocatedName is the file name an item's locator points at (the entry's base
// name for a zip entry, raw's for a loose file).
func LocatedName(raw, locator string) string {
	if i := strings.Index(locator, "#"); i >= 0 {
		locator = locator[:i]
	}
	if strings.HasPrefix(locator, "zip:") {
		parts := strings.Split(strings.TrimPrefix(locator, "zip:"), "!/")
		return path.Base(parts[len(parts)-1])
	}
	return filepath.Base(raw)
}

func extractEntry(zipPath, name, tmp string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == name {
			return spill(f, tmp)
		}
	}
	return "", errors.New("entry not found in zip")
}
