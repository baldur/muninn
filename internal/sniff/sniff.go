// Package sniff describes the structure of an export without its content,
// so a reader for a new format can be written by someone (or something)
// that must not see the data. It reports entry names to a limited depth,
// file types, JSON key paths and types, CSV column names, mail header
// names and counts. Never values.
//
// Keys are structure in most formats, but some formats use data as keys
// (dates, addresses, names). Objects with many keys, and keys that look
// like data, are collapsed to a count.
package sniff

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Options struct {
	Depth      int // path depth shown for zip entries (default 2)
	MaxSamples int // entries of each extension to look inside (default 3)
	Entry      string
}

// File writes a structural description of path to w.
func File(w io.Writer, p string, opt Options) error {
	if opt.Depth <= 0 {
		opt.Depth = 2
	}
	if opt.MaxSamples <= 0 {
		opt.MaxSamples = 3
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return sniffDir(w, p, opt)
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 4)
	n, _ := io.ReadFull(f, head)
	f.Seek(0, io.SeekStart)
	if bytes.HasPrefix(head[:n], []byte("PK\x03\x04")) {
		return sniffZip(w, p, opt)
	}
	st, _ := f.Stat()
	fmt.Fprintf(w, "file: %s, %d bytes\n", strings.ToLower(path.Ext(p)), st.Size())
	return sniffStream(w, strings.ToLower(path.Ext(p)), f, "")
}

// entry is one file inside a zip or a folder.
type entry struct {
	name string // slash-separated, relative
	size uint64
	open func() (io.ReadCloser, error)
}

func sniffZip(w io.Writer, p string, opt Options) error {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return err
	}
	defer zr.Close()
	var es []entry
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		es = append(es, entry{f.Name, f.UncompressedSize64, f.Open})
	}
	fmt.Fprintf(w, "zip: %d entries", len(zr.File))
	return describe(w, es, opt)
}

// sniffDir describes an unpacked export (a Takeout folder, say) like a zip.
// Top-level names are anonymised unless they are "Takeout": loose files and
// folders next to it are often named by the person.
func sniffDir(w io.Writer, root string, opt Options) error {
	var es []entry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if parts[0] != "Takeout" {
			parts[0] = anonName(parts[0])
		}
		es = append(es, entry{strings.Join(parts, "/"), uint64(info.Size()), func() (io.ReadCloser, error) { return os.Open(p) }})
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "folder: %d files", len(es))
	return describe(w, es, opt)
}

func describe(w io.Writer, es []entry, opt Options) error {
	type agg struct {
		n    int
		size uint64
	}
	byExt := map[string]*agg{}
	byDir := map[string]*agg{}
	var total uint64
	for _, f := range es {
		ext := strings.ToLower(path.Ext(f.name))
		if ext == "" {
			ext = "(none)"
		}
		if byExt[ext] == nil {
			byExt[ext] = &agg{}
		}
		byExt[ext].n++
		byExt[ext].size += f.size
		total += f.size
		parts := strings.Split(f.name, "/")
		d := strings.Join(parts[:min(opt.Depth, len(parts)-1)], "/")
		if d == "" {
			d = "."
		}
		if byDir[d] == nil {
			byDir[d] = &agg{}
		}
		byDir[d].n++
		byDir[d].size += f.size
	}
	fmt.Fprintf(w, ", %s uncompressed\n\nby type:\n", human(total))
	for _, k := range sortedKeys(byExt) {
		fmt.Fprintf(w, "  %-10s %7d  %s\n", k, byExt[k].n, human(byExt[k].size))
	}
	fmt.Fprintf(w, "\nfolders (to depth %d; deeper names can be personal, e.g. album names):\n", opt.Depth)
	for _, k := range sortedKeys(byDir) {
		fmt.Fprintf(w, "  %-50s %7d  %s\n", k, byDir[k].n, human(byDir[k].size))
	}

	// Look inside a few entries of each structured type.
	samples := map[string]int{}
	for _, f := range es {
		ext := strings.ToLower(path.Ext(f.name))
		if opt.Entry != "" && f.name != opt.Entry {
			continue
		}
		switch ext {
		case ".json", ".csv", ".ics", ".mbox", ".vcf", ".html", ".txt":
		default:
			continue
		}
		if opt.Entry == "" && samples[ext] >= opt.MaxSamples {
			continue
		}
		samples[ext]++
		rc, err := f.open()
		if err != nil {
			continue
		}
		fmt.Fprintf(w, "\n== a %s entry at depth %d, %s\n", ext, strings.Count(f.name, "/"), human(f.size))
		parts := strings.Split(f.name, "/")
		dir := strings.Join(parts[:min(opt.Depth, len(parts)-1)], "/")
		if len(parts)-1 > opt.Depth {
			dir += "/…"
		}
		if dir != "" {
			dir += "/"
		}
		fmt.Fprintf(w, "   name: %s%s\n", dir, anonName(path.Base(f.name)))
		sniffStream(w, ext, rc, "   ")
		rc.Close()
	}
	return nil
}

// anonName keeps a file name's shape: digits become 9, letters a, so
// "2019_JUNE.json" stays recognisable but "Ada Example.ics" doesn't leak.
func anonName(s string) string {
	ext := path.Ext(s)
	base := strings.TrimSuffix(s, ext)
	if knownNames[strings.ToLower(base)] {
		return s
	}
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= '0' && r <= '9':
			b.WriteByte('9')
		case r == '_' || r == '-' || r == '.' || r == ' ':
			b.WriteRune(r)
		default:
			b.WriteByte('a')
		}
	}
	return b.String() + ext
}

var knownNames = map[string]bool{"history": true, "watch-history": true, "search-history": true, "myactivity": true,
	"records": true, "settings": true, "metadata": true, "activities": true, "profile": true, "archive_browser": true}

func sniffStream(w io.Writer, ext string, r io.Reader, indent string) error {
	switch ext {
	case ".json":
		return sniffJSON(w, r, indent)
	case ".csv":
		return sniffCSV(w, r, indent)
	case ".ics", ".vcf":
		return sniffLines(w, r, indent, regexp.MustCompile(`^([A-Z][A-Z0-9-]*)[;:]`))
	case ".mbox":
		return sniffMbox(w, r, indent)
	}
	return sniffText(w, r, indent)
}

// ---- JSON ----

type node struct {
	count    int
	types    map[string]int
	keys     map[string]*node
	items    *node
	mapCount int // objects collapsed because their keys look like data
}

func newNode() *node { return &node{types: map[string]int{}, keys: map[string]*node{}} }

var dataKey = regexp.MustCompile(`@|^\d{4}-\d{2}|^\d+$|^[0-9a-f]{16,}$|\s.*\s`)

func sniffJSON(w io.Writer, r io.Reader, indent string) error {
	dec := json.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	dec.UseNumber()
	root := newNode()
	if err := walk(dec, root, 0); err != nil && err != io.EOF {
		fmt.Fprintf(w, "%s(not valid JSON past this point)\n", indent)
	}
	printNode(w, root, indent+"$", indent)
	return nil
}

func walk(dec *json.Decoder, n *node, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	n.count++
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			n.types["object"]++
			var keys []string
			children := map[string]*node{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string)
				keys = append(keys, k)
				c := newNode()
				if err := walk(dec, c, depth+1); err != nil {
					return err
				}
				children[k] = c
			}
			dec.Token() // }
			looksLikeData := len(keys) > 50
			spaced := 0
			for _, k := range keys {
				if dataKey.MatchString(k) {
					looksLikeData = true
				}
				if strings.Contains(strings.TrimSpace(k), " ") {
					spaced++
				}
			}
			// Several keys that are phrases ("Ada Example", "Trip to Paris") are
			// almost always data used as keys, not a schema.
			if len(keys) >= 2 && spaced*2 >= len(keys) {
				looksLikeData = true
			}
			if looksLikeData {
				n.mapCount++
				if n.keys["<key>"] == nil {
					n.keys["<key>"] = newNode()
				}
				for _, c := range children {
					merge(n.keys["<key>"], c)
				}
			} else {
				for k, c := range children {
					if n.keys[k] == nil {
						n.keys[k] = newNode()
					}
					merge(n.keys[k], c)
				}
			}
		case '[':
			n.types["array"]++
			if n.items == nil {
				n.items = newNode()
			}
			for dec.More() {
				if err := walk(dec, n.items, depth+1); err != nil {
					return err
				}
			}
			dec.Token() // ]
		}
	case string:
		n.types["string"]++
	case json.Number:
		n.types["number"]++
	case bool:
		n.types["bool"]++
	case nil:
		n.types["null"]++
	}
	return nil
}

func merge(dst, src *node) {
	dst.count += src.count
	dst.mapCount += src.mapCount
	for t, c := range src.types {
		dst.types[t] += c
	}
	for k, c := range src.keys {
		if dst.keys[k] == nil {
			dst.keys[k] = newNode()
		}
		merge(dst.keys[k], c)
	}
	if src.items != nil {
		if dst.items == nil {
			dst.items = newNode()
		}
		merge(dst.items, src.items)
	}
}

func printNode(w io.Writer, n *node, p, indent string) {
	var types []string
	for _, t := range sortedKeys(n.types) {
		types = append(types, fmt.Sprintf("%s×%d", t, n.types[t]))
	}
	extra := ""
	if n.mapCount > 0 {
		extra = fmt.Sprintf("  (keys look like data: collapsed in %d objects)", n.mapCount)
	}
	fmt.Fprintf(w, "%s  %s%s\n", p, strings.Join(types, " "), extra)
	if n.items != nil {
		printNode(w, n.items, p+"[]", indent)
	}
	for _, k := range sortedKeys(n.keys) {
		printNode(w, n.keys[k], indent+strings.TrimPrefix(p, indent)+"."+k, indent)
	}
}

// ---- CSV, mail, text ----

func sniffCSV(w io.Writer, r io.Reader, indent string) error {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	header, err := cr.Read()
	if err != nil {
		fmt.Fprintf(w, "%s(empty or unreadable CSV)\n", indent)
		return nil
	}
	rows, empty := 0, make([]int, len(header))
	numeric := make([]int, len(header))
	for {
		rec, err := cr.Read()
		if err != nil {
			break
		}
		rows++
		for i := range header {
			if i >= len(rec) || strings.TrimSpace(rec[i]) == "" {
				empty[i]++
			} else if isNumber(rec[i]) {
				numeric[i]++
			}
		}
	}
	fmt.Fprintf(w, "%scsv: %d columns, %d rows\n", indent, len(header), rows)
	for i, h := range header {
		kind := "text"
		if rows > 0 && numeric[i] >= (rows-empty[i])*9/10 && numeric[i] > 0 {
			kind = "number"
		}
		fmt.Fprintf(w, "%s  %-36q %-6s %d empty\n", indent, strings.TrimPrefix(h, "\ufeff"), kind, empty[i])
	}
	return nil
}

var reNumber = regexp.MustCompile(`^-?[\d,]*\.?\d+$`)

func isNumber(s string) bool { return reNumber.MatchString(strings.TrimSpace(s)) }

func sniffMbox(w io.Writer, r io.Reader, indent string) error {
	br := bufio.NewReaderSize(r, 1<<20)
	headers := map[string]int{}
	msgs := 0
	inHeader := false
	prevBlank := true
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			t := strings.TrimRight(line, "\r\n")
			switch {
			case prevBlank && strings.HasPrefix(t, "From "):
				msgs++
				inHeader = true
			case inHeader && t == "":
				inHeader = false
			case inHeader && !strings.HasPrefix(t, " ") && !strings.HasPrefix(t, "\t"):
				if k, _, ok := strings.Cut(t, ":"); ok && !strings.Contains(k, " ") {
					headers[strings.ToLower(k)]++
				}
			}
			prevBlank = t == ""
		}
		if err != nil {
			break
		}
	}
	fmt.Fprintf(w, "%smbox: %d messages; header fields:\n", indent, msgs)
	for _, k := range sortedKeys(headers) {
		if headers[k]*100 >= msgs { // fields on at least 1% of messages
			fmt.Fprintf(w, "%s  %-28s %d\n", indent, k, headers[k])
		}
	}
	return nil
}

func sniffLines(w io.Writer, r io.Reader, indent string, prop *regexp.Regexp) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	counts := map[string]int{}
	for sc.Scan() {
		if m := prop.FindStringSubmatch(sc.Text()); m != nil {
			counts[m[1]]++
		}
	}
	fmt.Fprintf(w, "%sproperties:\n", indent)
	for _, k := range sortedKeys(counts) {
		fmt.Fprintf(w, "%s  %-24s %d\n", indent, k, counts[k])
	}
	return nil
}

func sniffText(w io.Writer, r io.Reader, indent string) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	lines, words := 0, 0
	for sc.Scan() {
		lines++
		words += len(strings.Fields(sc.Text()))
	}
	fmt.Fprintf(w, "%stext: %d lines, %d words\n", indent, lines, words)
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func human(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
