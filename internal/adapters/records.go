package adapters

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Data files (JSON, JSON Lines, CSV, TSV) from any service, read without
// knowing the service.
//
// A small file is one document, like any other. A big one is cut into
// slices of whole records, each small enough for a local model to read in
// one go, and each slice becomes a "records" item for the records-describe
// recipe, which works out what the records are (chats, activities, sleep,
// purchases...) and what they say. No reader per service: the model sorts
// it out. A record too big for one slice (a long chat) is cut into
// consecutive parts so nothing is left out.
//
// What counts as a record:
//   - JSON: the elements of the top-level list; for an object, the elements
//     of each list inside it (a few levels down, tagged with where they
//     came from), with its other fields kept as one record of their own.
//   - JSON Lines: each line.
//   - CSV/TSV: each row, with the header repeated at the top of every slice.

// SliceChars is the most text one records item holds. It is below the
// work pipeline's per-item budget (7600) so a slice reaches the model whole.
const SliceChars = 6000

// maxDataFile is the biggest data file read into memory; bigger ones are
// kept in raw/ and marked, not read.
const maxDataFile = 2 << 30

type slicer struct {
	base    *Item // the file's own item: name, locator, format
	emit    func(Record) error
	cur     bytes.Buffer
	n       int // records in cur
	part    int
	header  string // CSV header, repeated per slice
	records int    // records seen in the file
}

func (s *slicer) add(rec string) error {
	s.records++
	if len(rec) > SliceChars-len(s.header) {
		if err := s.flush(); err != nil {
			return err
		}
		return s.long(rec)
	}
	if s.cur.Len()+len(rec)+1 > SliceChars-len(s.header) {
		if err := s.flush(); err != nil {
			return err
		}
	}
	s.cur.WriteString(rec)
	s.cur.WriteByte('\n')
	s.n++
	return nil
}

// long cuts one oversized record into consecutive parts.
func (s *slicer) long(rec string) error {
	room := SliceChars - len(s.header) - 64
	for i, total := 0, (len(rec)+room-1)/room; len(rec) > 0; i++ {
		chunk := cutAt(rec, room)
		if chunk == "" { // a single character wider than room cannot happen at these sizes, but never loop forever
			chunk = rec
		}
		rec = rec[len(chunk):]
		s.cur.WriteString(fmt.Sprintf("[one record, part %d of about %d]\n", i+1, total))
		s.cur.WriteString(chunk)
		s.cur.WriteByte('\n')
		s.n = 1
		if err := s.flushAs(true); err != nil {
			return err
		}
	}
	return nil
}

func (s *slicer) flush() error { return s.flushAs(false) }

func (s *slicer) flushAs(partial bool) error {
	if s.cur.Len() == 0 {
		return nil
	}
	s.part++
	body := s.header + s.cur.String()
	sum := sha256.Sum256([]byte(body))
	meta := map[string]any{}
	for k, v := range s.base.Meta {
		meta[k] = v
	}
	meta["part"] = s.part
	meta["records"] = s.n
	if partial {
		meta["partial_record"] = true
	}
	it := &Item{
		Kind:       "records",
		ExternalID: "rec:" + hex.EncodeToString(sum[:16]),
		Title:      fmt.Sprintf("%s (part %d)", s.base.Title, s.part),
		Body:       strings.TrimRight(body, "\n"),
		Locator:    fmt.Sprintf("%s#part=%d", s.base.Locator, s.part),
		Meta:       meta,
	}
	s.cur.Reset()
	s.n = 0
	return s.emit(Record{Item: it})
}

// splitRecords reads a data file. it is the file's own item, already
// carrying its hash, name and locator; a small file is emitted as it,
// a document.
func splitRecords(path string, it *Item, emit func(Record) error) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.Size() > maxDataFile {
		it.Meta["extract_error"] = "data file too large to read"
		return emit(Record{Item: it})
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(toUTF8(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))))
	if len(text) <= SliceChars {
		it.Body = text
		if len(strings.Fields(text)) < 2 {
			it.Meta["empty"] = true
		}
		return emit(Record{Item: it})
	}
	s := &slicer{base: it, emit: emit}
	ext := strings.ToLower(filepath.Ext(it.Title))
	switch ext {
	case ".csv", ".tsv":
		err = s.csvRows(text, ext == ".tsv")
	case ".jsonl", ".ndjson":
		err = s.jsonLines(text)
	default:
		err = s.json([]byte(text))
		if errors.Is(err, errNotJSON) { // some ".json" files are JSON Lines
			s = &slicer{base: it, emit: emit}
			err = s.jsonLines(text)
		}
	}
	if err != nil {
		return err
	}
	return s.flush()
}

var errNotJSON = errors.New("not one JSON value")

func (s *slicer) json(b []byte) error {
	var v json.RawMessage
	if err := json.Unmarshal(b, &v); err != nil {
		return errNotJSON
	}
	return s.walk(v, "", 0)
}

// walk emits the records in v: list elements, or the lists inside an object.
func (s *slicer) walk(v json.RawMessage, where string, depth int) error {
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return nil
	}
	tag := func(e json.RawMessage) string {
		var c bytes.Buffer
		if json.Compact(&c, e) != nil {
			c.Reset()
			c.Write(e)
		}
		if where == "" {
			return c.String()
		}
		return where + ": " + c.String()
	}
	switch v[0] {
	case '[':
		var elems []json.RawMessage
		if err := json.Unmarshal(v, &elems); err != nil {
			return err
		}
		if len(elems) == 1 && depth < 4 { // a list wrapping one object: look inside it
			return s.walk(elems[0], where, depth+1)
		}
		for _, e := range elems {
			if err := s.add(tag(e)); err != nil {
				return err
			}
		}
		return nil
	case '{':
		if depth >= 4 {
			return s.add(tag(v))
		}
		var fields []kv
		if err := orderedFields(v, &fields); err != nil {
			return s.add(tag(v))
		}
		rest := map[string]json.RawMessage{}
		var restOrder []string
		for _, f := range fields {
			val := bytes.TrimSpace(f.v)
			name := f.k
			if where != "" {
				name = where + "." + f.k
			}
			if len(val) > 0 && (val[0] == '[' || (val[0] == '{' && len(val) > SliceChars/2)) {
				if err := s.walk(val, name, depth+1); err != nil {
					return err
				}
				continue
			}
			rest[f.k] = val
			restOrder = append(restOrder, f.k)
		}
		if len(rest) > 0 {
			var b bytes.Buffer
			b.WriteByte('{')
			for i, k := range restOrder {
				if i > 0 {
					b.WriteByte(',')
				}
				kb, _ := json.Marshal(k)
				b.Write(kb)
				b.WriteByte(':')
				b.Write(rest[k])
			}
			b.WriteByte('}')
			return s.add(tag(b.Bytes()))
		}
		return nil
	default:
		return s.add(tag(v))
	}
}

type kv struct {
	k string
	v json.RawMessage
}

// orderedFields reads an object's fields in file order.
func orderedFields(v json.RawMessage, out *[]kv) error {
	dec := json.NewDecoder(bytes.NewReader(v))
	if _, err := dec.Token(); err != nil {
		return err
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		k, _ := t.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return err
		}
		*out = append(*out, kv{k, val})
	}
	return nil
}

func (s *slicer) jsonLines(text string) error {
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 256<<20)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			if err := s.add(l); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

func (s *slicer) csvRows(text string, tab bool) error {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	if tab {
		r.Comma = '\t'
	}
	line := func(row []string) string {
		var b bytes.Buffer
		w := csv.NewWriter(&b)
		if tab {
			w.Comma = '\t'
		}
		w.Write(row)
		w.Flush()
		return strings.TrimRight(b.String(), "\r\n")
	}
	first := true
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if first {
			s.header = cutAt(line(row), SliceChars/4) + "\n"
			first = false
			continue
		}
		if err := s.add(line(row)); err != nil {
			return err
		}
	}
}
