package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Documents reads loose files dropped in the inbox: PDFs, Word files,
// text, and images (scans, photos of letters, screenshots).
//
// It only gets the text out; what a document *is* (a payslip, a contract)
// is decided later by the document-classify recipe on a local model.
// PDF text needs `pdftotext` (brew install poppler); without it, or for a
// scanned PDF with no text layer, the item is kept with needs_ocr set.
// Images become "image" items for the image-describe recipe.
type Documents struct{}

func (Documents) Name() string     { return "documents" }
func (Documents) Provider() string { return "documents" }

var docExts = map[string]string{
	".pdf": "pdf", ".docx": "docx", ".txt": "text", ".md": "text", ".rtf": "text", ".csv": "text",
	".jpg": "image", ".jpeg": "image", ".png": "image", ".heic": "image", ".tif": "image", ".tiff": "image", ".webp": "image",
}

func (Documents) Detect(p *Probe) bool {
	_, ok := docExts[strings.ToLower(filepath.Ext(p.Name))]
	return ok
}

const maxDocText = 200_000

func (Documents) Extract(ctx context.Context, path string, emit func(Record) error) error {
	ext := strings.ToLower(filepath.Ext(path))
	kind := docExts[ext]
	sum, size, err := fileSHA(path)
	if err != nil {
		return err
	}
	it := &Item{
		Kind:       "document",
		ExternalID: "sha:" + sum,
		Title:      filepath.Base(path),
		Locator:    "file",
		Meta:       map[string]any{"format": kind, "ext": ext, "size": size},
	}
	var text string
	switch kind {
	case "image":
		it.Kind = "image"
	case "text":
		b, err := io.ReadAll(io.LimitReader(mustOpen(path), maxDocText*4))
		if err != nil {
			return err
		}
		text = toUTF8(b)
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
		text = text[:maxDocText]
		it.Meta["truncated"] = true
	}
	if it.Kind == "document" && len(strings.Fields(text)) < 5 {
		it.Meta["needs_ocr"] = true // scanned, or no text layer
	}
	it.Body = text
	return emit(Record{Item: it})
}

var reBlankRuns = regexp.MustCompile(`\n[ \t]*\n[\s]*\n+`)

func mustOpen(path string) io.Reader {
	f, err := os.Open(path)
	if err != nil {
		return bytes.NewReader(nil)
	}
	return f
}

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
