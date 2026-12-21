package adapters

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Documents reads loose files dropped in the inbox: PDFs, Word files,
// text, web pages, data files, images (scans, photos of letters,
// screenshots) and videos. The same code reads each file inside a zip
// (see Archive).
//
// It only gets the text out; what a document *is* (a payslip, a contract,
// a chat log) is decided later by a local model: document-classify for
// documents, records-describe for slices of data files (JSON, CSV), which
// are cut into pieces a model can read (see records.go).
// Word .doc, .rtf and .odt need macOS's textutil.
// PDF text needs `pdftotext` (brew install poppler); without it, or for a
// scanned PDF with no text layer, the item is kept with needs_ocr set.
// Images become "image" items for the image-describe recipe, and videos
// "video" items; both take their date, place and camera from the file's own
// metadata (EXIF; ffprobe for videos) or, failing that, a date in the name.
type Documents struct{}

func (Documents) Name() string     { return "documents" }
func (Documents) Provider() string { return "documents" }

var docExts = map[string]string{
	".pdf": "pdf", ".docx": "docx", ".txt": "text", ".md": "text", ".log": "text",
	".doc": "textutil", ".rtf": "textutil", ".odt": "textutil",
	".html": "html", ".htm": "html", ".xhtml": "html",
	".xml": "text", ".gpx": "text", ".tcx": "text", ".kml": "text", ".ics": "text", ".vcf": "text", ".yaml": "text", ".yml": "text",
	".enex": "enex",
	".json": "records", ".jsonl": "records", ".ndjson": "records", ".csv": "records", ".tsv": "records",
	".jpg": "image", ".jpeg": "image", ".png": "image", ".heic": "image", ".tif": "image", ".tiff": "image", ".webp": "image",
	".mp4": "video", ".mov": "video", ".m4v": "video", ".3gp": "video", ".mts": "video", ".m2ts": "video",
	".mkv": "video", ".avi": "video", ".webm": "video", ".mpg": "video", ".mpeg": "video",
}

func (Documents) Detect(p *Probe) bool {
	_, ok := docExts[strings.ToLower(filepath.Ext(p.Name))]
	return ok
}

const maxDocText = 200_000

func (Documents) Extract(ctx context.Context, path string, emit func(Record) error) error {
	return readFile(ctx, path, filepath.Base(path), "file", emit)
}

// readable says whether readFile knows the extension.
func readable(name string) bool {
	_, ok := docExts[strings.ToLower(filepath.Ext(name))]
	return ok
}

// readFile reads one file on disk. name is the file's own name (for a zip
// entry, its path inside the zip) and locator says where it lives in the
// raw export: "file" for a loose file, "zip:a/b.pdf" for an entry.
func readFile(ctx context.Context, path, name, locator string, emit func(Record) error) error {
	ext := strings.ToLower(filepath.Ext(name))
	kind := docExts[ext]
	sum, size, err := fileSHA(path)
	if err != nil {
		return err
	}
	it := &Item{
		Kind:       "document",
		ExternalID: "sha:" + sum,
		Title:      filepath.Base(name),
		Locator:    locator,
		Meta:       map[string]any{"format": kind, "ext": ext, "size": size},
	}
	if locator != "file" {
		it.Meta["path"] = name
	}
	var text string
	switch kind {
	case "image":
		it.Kind = "image"
		imageMeta(path).apply(it)
		if it.Time.IsZero() {
			nameDate(name, it)
		}
	case "video":
		it.Kind = "video"
		m, ok := videoMeta(ctx, path)
		if !ok {
			it.Meta["needs_tool"] = "ffprobe" // brew install ffmpeg, then muninn reprocess --all
		}
		m.apply(it)
		if it.Time.IsZero() {
			nameDate(name, it)
		}
	case "records":
		return splitRecords(path, it, emit)
	case "enex":
		return readENEX(path, name, locator, emit)
	case "text":
		b, err := readCapped(path, maxDocText*4)
		if err != nil {
			return err
		}
		text = toUTF8(b)
	case "html":
		b, err := readCapped(path, maxDocText*8)
		if err != nil {
			return err
		}
		text = htmlText(toUTF8(b))
	case "textutil":
		if bin, err := exec.LookPath("textutil"); err == nil {
			out, err := exec.CommandContext(ctx, bin, "-convert", "txt", "-stdout", path).Output()
			if err == nil {
				text = toUTF8(out)
			} else {
				it.Meta["extract_error"] = "textutil failed"
			}
		} else {
			it.Meta["extract_error"] = "textutil not available (macOS only)"
		}
	case "docx":
		text, err = docxText(path)
		if err != nil {
			it.Meta["extract_error"] = "docx unreadable"
		}
	case "pdf":
		if bin, err := exec.LookPath("pdftotext"); err == nil {
			out, err := exec.CommandContext(ctx, bin, "-layout", "-enc", "UTF-8", path, "-").Output()
			if err == nil {
				text = string(out)
			} else {
				it.Meta["extract_error"] = "pdftotext failed"
			}
		} else {
			it.Meta["extract_error"] = "pdftotext not installed"
		}
	}
	text = strings.TrimSpace(reBlankRuns.ReplaceAllString(text, "\n\n"))
	if len(text) > maxDocText {
		text = cutAt(text, maxDocText)
		it.Meta["truncated"] = true
	}
	if it.Kind == "document" && len(strings.Fields(text)) < 5 {
		it.Meta["needs_ocr"] = true // scanned, or no text layer
	}
	it.Body = text
	return emit(Record{Item: it})
}

// nameDate falls back to a date in the file's name (IMG_20190612_143310.jpg).
func nameDate(name string, it *Item) {
	if t, ok := dateFromName(name); ok {
		it.Time = t
		it.Meta["date_source"] = "filename"
		it.Meta["date_local"] = true
	}
}

func readCapped(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// cutAt shortens s to at most n bytes without splitting a UTF-8 character.
func cutAt(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var (
	reHTMLDrop  = regexp.MustCompile(`(?is)<(script|style|head|noscript|svg)\b.*?</(script|style|head|noscript|svg)>`)
	reHTMLBreak = regexp.MustCompile(`(?i)<(br|/p|/div|/li|/tr|/h[1-6]|/table|/section|/article)\b[^>]*>`)
	reHTMLCell  = regexp.MustCompile(`(?i)</t[dh]>`)
	reSpaces    = regexp.MustCompile(`[ \t\r\f\v]+`)
)

// htmlText turns a web page into plain text: scripts and styles go, block
// ends become line breaks, tags go, entities are decoded.
func htmlText(s string) string {
	s = reHTMLDrop.ReplaceAllString(s, " ")
	s = reHTMLBreak.ReplaceAllString(s, "\n")
	s = reHTMLCell.ReplaceAllString(s, "\t")
	s = reXMLTag.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(html.UnescapeString(s), "\u00a0", " ")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(l, " "))
	}
	return strings.Join(lines, "\n")
}

var reBlankRuns = regexp.MustCompile(`\n[ \t]*\n[\s]*\n+`)

func fileSHA(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// toUTF8 passes UTF-8 through and treats anything else as Latin-1.
func toUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

var (
	reDocxPara = regexp.MustCompile(`</w:p>`)
	reDocxTab  = regexp.MustCompile(`<w:tab/>`)
	reXMLTag   = regexp.MustCompile(`<[^>]+>`)
)

func docxText(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
		rc.Close()
		if err != nil {
			return "", err
		}
		s := reDocxPara.ReplaceAllString(string(b), "\n")
		s = reDocxTab.ReplaceAllString(s, "\t")
		s = reXMLTag.ReplaceAllString(s, "")
		return htmlUnescape(s), nil
	}
	return "", nil
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'").Replace(s)
}
