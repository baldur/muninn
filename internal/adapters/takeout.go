package adapters

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Takeout reads a Google Takeout export: a zip (one of the parts, if Takeout split
// the export) or the unpacked folder. Products are recognised by file shape rather than folder
// names, because Takeout localises folder names to the account's language.
//
//	*.mbox                                   → gmail emails (same items as a direct mbox drop)
//	Chrome .../History.json                  → chrome web visits
//	*.json arrays of {header, title, time}   → My Activity / YouTube watch and search history
//	Semantic Location History/YYYY/*.json    → google-location place visits and trips
//	*.ics                                    → google-calendar events
//	Google Photos sidecars (*.json with photoTakenTime) → google-photos photo metadata
//
// Media files stay in raw/; items point at them by path ("zip:" or "file:").
//
// Built from Google's documented and commonly observed formats, not from a
// real export: run `muninn sniff` on a Takeout zip to compare when a
// product reads zero items.
type Takeout struct{}

func (Takeout) Name() string     { return "google-takeout" }
func (Takeout) Provider() string { return "google" }

func (Takeout) Detect(p *Probe) bool {
	return anyPrefix(p.ZipNames, "Takeout/") || anyPrefix(p.DirNames, "Takeout/")
}

// tfile is one file of a Takeout export, inside a zip or an unpacked folder.
type tfile struct {
	Name   string // slash-separated, relative to the zip or folder root
	prefix string // locator scheme: "zip:" or "file:"
	open   func() (io.ReadCloser, error)
}

func (f *tfile) Open() (io.ReadCloser, error) { return f.open() }
func (f *tfile) loc() string                  { return f.prefix + f.Name }

// takeoutFiles lists an export's files, from a zip or an unpacked folder.
func takeoutFiles(root string) ([]*tfile, func(), error) {
	if st, err := os.Stat(root); err == nil && st.IsDir() {
		var fs []*tfile
		err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			fs = append(fs, &tfile{Name: filepath.ToSlash(rel), prefix: "file:", open: func() (io.ReadCloser, error) { return os.Open(p) }})
			return nil
		})
		return fs, func() {}, err
	}
	zr, err := zip.OpenReader(root)
	if err != nil {
		return nil, nil, err
	}
	var fs []*tfile
	for _, zf := range zr.File {
		fs = append(fs, &tfile{Name: zf.Name, prefix: "zip:", open: zf.Open})
	}
	return fs, func() { zr.Close() }, nil
}

func (Takeout) Extract(ctx context.Context, root string, emit func(Record) error) error {
	files, done, err := takeoutFiles(root)
	if err != nil {
		return err
	}
	defer done()
	read := 0
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := f.Name
		lower := strings.ToLower(name)
		var fn func(context.Context, *tfile, func(Record) error) (bool, error)
		switch {
		case strings.HasSuffix(lower, ".mbox"):
			fn = takeoutMbox
		case strings.HasSuffix(lower, ".ics"):
			fn = takeoutICS
		case strings.HasSuffix(lower, "/history.json") && strings.Contains(lower, "chrome"):
			fn = takeoutChrome
		case strings.Contains(lower, "semantic location history/") && strings.HasSuffix(lower, ".json"):
			fn = takeoutSemantic
		case strings.HasSuffix(lower, ".json"):
			fn = takeoutJSON
		default:
			continue
		}
		ok, err := fn(ctx, f, emit)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if ok {
			read++
		}
	}
	if read == 0 {
		return ErrNoExtractor // nothing in this part is readable yet; kept for later
	}
	return nil
}

func takeoutMbox(ctx context.Context, f *tfile, emit func(Record) error) (bool, error) {
	rc, err := f.Open()
	if err != nil {
		return false, err
	}
	defer rc.Close()
	return true, extractMbox(ctx, rc, f.loc()+"#", emit)
}

// ---- Chrome ----

func takeoutChrome(ctx context.Context, f *tfile, emit func(Record) error) (bool, error) {
	rc, err := f.Open()
	if err != nil {
		return false, err
	}
	defer rc.Close()
	var doc struct {
		History []struct {
			Title      string `json:"title"`
			URL        string `json:"url"`
			TimeUsec   int64  `json:"time_usec"`
			Transition string `json:"page_transition"`
			ClientID   string `json:"client_id"`
		} `json:"Browser History"`
	}
	if err := json.NewDecoder(rc).Decode(&doc); err != nil {
		return false, err
	}
	for i, h := range doc.History {
		t := time.UnixMicro(h.TimeUsec).UTC()
		it := &Item{
			Provider: "chrome", Kind: "web-visit",
			ExternalID: fmt.Sprintf("%d|%s", h.TimeUsec, h.URL),
			Time:       t, Title: h.Title, Body: h.URL,
			Locator: fmt.Sprintf("%s#%d", f.loc(), i),
			Meta:    map[string]any{"url": h.URL, "transition": h.Transition},
		}
		if err := emit(Record{Item: it}); err != nil {
			return true, err
		}
	}
	return len(doc.History) > 0, nil
}

// ---- My Activity, YouTube history, Photos sidecars (all .json) ----

func takeoutJSON(ctx context.Context, f *tfile, emit func(Record) error) (bool, error) {
	rc, err := f.Open()
	if err != nil {
		return false, err
	}
	defer rc.Close()
	br := bufio.NewReader(rc)
	first, err := firstNonSpace(br)
	if err != nil {
		return false, nil // empty file
	}
	switch first {
	case '[':
		return takeoutActivity(f, br, emit)
	case '{':
		return takeoutPhotoSidecar(f, br, emit)
	}
	return false, nil
}

func firstNonSpace(br *bufio.Reader) (byte, error) {
	for {
		b, err := br.Peek(1)
		if err != nil {
			return 0, err
		}
		if b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t' || b[0] == 0xEF || b[0] == 0xBB || b[0] == 0xBF {
			br.ReadByte()
			continue
		}
		return b[0], nil
	}
}

// takeoutActivity reads My Activity style arrays: YouTube watch/search
// history, Search, Maps, Assistant... Each entry has header (the product),
// title, optional titleUrl and subtitles, and time.
func takeoutActivity(f *tfile, r io.Reader, emit func(Record) error) (bool, error) {
	dec := json.NewDecoder(r)
	if _, err := dec.Token(); err != nil { // [
		return false, nil
	}
	n := 0
	for dec.More() {
		var e struct {
			Header    string `json:"header"`
			Title     string `json:"title"`
			TitleURL  string `json:"titleUrl"`
			Time      string `json:"time"`
			Subtitles []struct {
				Name string `json:"name"`
			} `json:"subtitles"`
			Products []string `json:"products"`
			Details  []struct {
				Name string `json:"name"`
			} `json:"details"`
		}
		if err := dec.Decode(&e); err != nil {
			return n > 0, nil // not an activity array after all
		}
		if e.Header == "" || e.Time == "" {
			if n == 0 {
				return false, nil
			}
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, e.Time)
		kind := "activity"
		base := strings.ToLower(path.Base(f.Name))
		switch {
		case strings.Contains(base, "watch-history"):
			kind = "video-watch"
		case strings.Contains(base, "search-history"):
			kind = "search"
		}
		provider := "google-activity"
		if strings.Contains(strings.ToLower(e.Header), "youtube") {
			provider = "youtube"
		}
		var channel []string
		for _, s := range e.Subtitles {
			channel = append(channel, s.Name)
		}
		it := &Item{
			Provider: provider, Kind: kind,
			ExternalID: e.Time + "|" + e.Title,
			Time:       t, Title: e.Title,
			Body:    strings.Join(channel, "; "),
			Locator: fmt.Sprintf("%s#%d", f.loc(), n),
			Meta:    map[string]any{"header": e.Header, "url": e.TitleURL, "products": e.Products},
		}
		if len(e.Details) > 0 {
			it.Meta["ad"] = true // "From Google Ads" entries
		}
		if err := emit(Record{Item: it}); err != nil {
			return true, err
		}
		n++
	}
	return n > 0, nil
}

// takeoutPhotoSidecar reads the metadata Google Photos writes next to each
// photo or video (IMG_1234.jpg.json, or ...supplemental-metadata.json).
func takeoutPhotoSidecar(f *tfile, r io.Reader, emit func(Record) error) (bool, error) {
	var s struct {
		Title          string `json:"title"`
		Description    string `json:"description"`
		PhotoTakenTime struct {
			Timestamp string `json:"timestamp"`
		} `json:"photoTakenTime"`
		GeoData struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		} `json:"geoData"`
		People []struct {
			Name string `json:"name"`
		} `json:"people"`
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r).Decode(&s); err != nil || s.PhotoTakenTime.Timestamp == "" || s.Title == "" {
		return false, nil // some other JSON (album metadata, settings)
	}
	sec, _ := strconv.ParseInt(s.PhotoTakenTime.Timestamp, 10, 64)
	t := time.Unix(sec, 0).UTC()
	media := strings.TrimSuffix(f.Name, ".json")
	media = reSupplemental.ReplaceAllString(media, "")
	var people []string
	for _, p := range s.People {
		people = append(people, p.Name)
	}
	it := &Item{
		Provider: "google-photos", Kind: "photo",
		ExternalID: s.Title + "|" + s.PhotoTakenTime.Timestamp, // the same photo in two albums is one item
		Time:       t, Title: s.Title, Body: s.Description, People: people,
		Locator: f.prefix + media,
		Meta:    map[string]any{"album_path": path.Dir(f.Name)},
	}
	if s.GeoData.Latitude != 0 || s.GeoData.Longitude != 0 {
		it.Place = fmt.Sprintf("%.5f,%.5f", s.GeoData.Latitude, s.GeoData.Longitude)
	}
	return true, emit(Record{Item: it})
}

var reSupplemental = regexp.MustCompile(`\.supplemental-metadata.*$|\.supp[a-z-]*$`)

// ---- Location ----

func takeoutSemantic(ctx context.Context, f *tfile, emit func(Record) error) (bool, error) {
	rc, err := f.Open()
	if err != nil {
		return false, err
	}
	defer rc.Close()
	type duration struct {
		Start   string `json:"startTimestamp"`
		End     string `json:"endTimestamp"`
		StartMs string `json:"startTimestampMs"`
		EndMs   string `json:"endTimestampMs"`
	}
	var doc struct {
		TimelineObjects []struct {
			PlaceVisit *struct {
				Location struct {
					Name     string `json:"name"`
					Address  string `json:"address"`
					PlaceID  string `json:"placeId"`
					LatE7    int64  `json:"latitudeE7"`
					LngE7    int64  `json:"longitudeE7"`
					Semantic string `json:"semanticType"`
				} `json:"location"`
				Duration duration `json:"duration"`
			} `json:"placeVisit"`
			ActivitySegment *struct {
				Duration     duration `json:"duration"`
				ActivityType string   `json:"activityType"`
				Distance     float64  `json:"distance"`
				StartLoc     struct {
					LatE7 int64 `json:"latitudeE7"`
					LngE7 int64 `json:"longitudeE7"`
				} `json:"startLocation"`
				EndLoc struct {
					LatE7 int64 `json:"latitudeE7"`
					LngE7 int64 `json:"longitudeE7"`
				} `json:"endLocation"`
			} `json:"activitySegment"`
		} `json:"timelineObjects"`
	}
	if err := json.NewDecoder(rc).Decode(&doc); err != nil {
		return false, err
	}
	ts := func(d duration) (time.Time, time.Time) {
		parse := func(s, ms string) time.Time {
			if s != "" {
				t, _ := time.Parse(time.RFC3339Nano, s)
				return t
			}
			if n, err := strconv.ParseInt(ms, 10, 64); err == nil {
				return time.UnixMilli(n).UTC()
			}
			return time.Time{}
		}
		return parse(d.Start, d.StartMs), parse(d.End, d.EndMs)
	}
	n := 0
	for i, o := range doc.TimelineObjects {
		var it *Item
		switch {
		case o.PlaceVisit != nil:
			pv := o.PlaceVisit
			s, e := ts(pv.Duration)
			it = &Item{
				Provider: "google-location", Kind: "place-visit",
				ExternalID: fmt.Sprintf("visit|%d|%s", s.Unix(), pv.Location.PlaceID),
				Time:       s, TimeEnd: e, Title: pv.Location.Name, Body: pv.Location.Address,
				Place: fmt.Sprintf("%.5f,%.5f", float64(pv.Location.LatE7)/1e7, float64(pv.Location.LngE7)/1e7),
				Meta:  map[string]any{"place_id": pv.Location.PlaceID, "semantic": pv.Location.Semantic},
			}
		case o.ActivitySegment != nil:
			as := o.ActivitySegment
			s, e := ts(as.Duration)
			it = &Item{
				Provider: "google-location", Kind: "trip",
				ExternalID: fmt.Sprintf("trip|%d|%s", s.Unix(), as.ActivityType),
				Time:       s, TimeEnd: e, Title: strings.ToLower(as.ActivityType),
				Place: fmt.Sprintf("%.5f,%.5f→%.5f,%.5f", float64(as.StartLoc.LatE7)/1e7, float64(as.StartLoc.LngE7)/1e7,
					float64(as.EndLoc.LatE7)/1e7, float64(as.EndLoc.LngE7)/1e7),
				Meta: map[string]any{"activity": as.ActivityType, "distance_m": as.Distance},
			}
		default:
			continue
		}
		it.Locator = fmt.Sprintf("%s#%d", f.loc(), i)
		if err := emit(Record{Item: it}); err != nil {
			return true, err
		}
		n++
	}
	return n > 0, nil
}

// ---- Calendar ----

func takeoutICS(ctx context.Context, f *tfile, emit func(Record) error) (bool, error) {
	rc, err := f.Open()
	if err != nil {
		return false, err
	}
	defer rc.Close()
	events, err := parseICS(rc)
	if err != nil {
		return false, err
	}
	calendar := strings.TrimSuffix(path.Base(f.Name), path.Ext(f.Name))
	for i, ev := range events {
		it := &Item{
			Provider: "google-calendar", Kind: "event",
			ExternalID: ev["UID"] + "|" + ev["RECURRENCE-ID"],
			Title:      ev["SUMMARY"], Body: ev["DESCRIPTION"], Place: ev["LOCATION"],
			Locator: fmt.Sprintf("%s#%d", f.loc(), i),
			Meta:    map[string]any{"calendar": calendar, "recurring": ev["RRULE"] != ""},
		}
		if ev["UID"] == "" {
			it.ExternalID = fmt.Sprintf("%s|%d", f.Name, i)
		}
		it.Time = parseICSTime(ev["DTSTART"], ev["DTSTART;TZID"])
		it.TimeEnd = parseICSTime(ev["DTEND"], ev["DTEND;TZID"])
		if err := emit(Record{Item: it}); err != nil {
			return true, err
		}
	}
	return true, nil
}

// parseICS returns the VEVENTs as property maps. Parameters other than
// TZID are dropped; TZID is kept as "PROP;TZID" = zone.
func parseICS(r io.Reader) ([]map[string]string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var lines []string
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), "\r")
		if (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")) && len(lines) > 0 {
			lines[len(lines)-1] += l[1:] // unfold
			continue
		}
		lines = append(lines, l)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	var events []map[string]string
	var cur map[string]string
	depth := 0
	for _, l := range lines {
		switch {
		case l == "BEGIN:VEVENT":
			cur, depth = map[string]string{}, 1
			continue
		case l == "END:VEVENT":
			if cur != nil {
				events = append(events, cur)
			}
			cur, depth = nil, 0
			continue
		case strings.HasPrefix(l, "BEGIN:") && cur != nil:
			depth++ // VALARM inside an event
			continue
		case strings.HasPrefix(l, "END:") && cur != nil:
			depth--
			continue
		}
		if cur == nil || depth != 1 {
			continue
		}
		key, val, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		name, params, _ := strings.Cut(key, ";")
		if _, seen := cur[name]; !seen {
			cur[name] = unescapeICS(val)
		}
		for _, p := range strings.Split(params, ";") {
			if tz, ok := strings.CutPrefix(p, "TZID="); ok {
				cur[name+";TZID"] = tz
			}
		}
	}
	return events, nil
}

func unescapeICS(s string) string {
	return strings.NewReplacer(`\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";", `\\`, `\`).Replace(s)
}

func parseICSTime(v, tzid string) time.Time {
	if v == "" {
		return time.Time{}
	}
	loc := time.UTC
	if tzid != "" {
		if l, err := time.LoadLocation(tzid); err == nil {
			loc = l
		}
	}
	for _, layout := range []string{"20060102T150405Z", "20060102T150405", "20060102"} {
		if t, err := time.ParseInLocation(layout, v, loc); err == nil {
			return t
		}
	}
	return time.Time{}
}
