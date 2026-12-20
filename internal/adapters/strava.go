package adapters

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"strings"
	"time"
)

// Strava reads a Strava bulk export zip ("Download or delete your
// account" → "Request your archive"). It reads activities.csv; the GPX/FIT
// files under activities/ stay in raw/ for a later route/place pass.
//
// Built from Strava's documented layout, not a real export: check a new
// export with `muninn sniff` if the column names have changed.
type Strava struct{}

func (Strava) Name() string     { return "strava" }
func (Strava) Provider() string { return "strava" }

func (Strava) Detect(p *Probe) bool {
	return hasEntry(p.ZipNames, "activities.csv") && (hasEntry(p.ZipNames, "profile.csv") || anyPrefix(p.ZipNames, "activities/"))
}

func hasEntry(names []string, base string) bool {
	for _, n := range names {
		if n == base || strings.HasSuffix(n, "/"+base) {
			return true
		}
	}
	return false
}

var stravaLayouts = []string{
	"Jan 2, 2006, 3:04:05 PM",
	"2 Jan 2006, 15:04:05",
	"2006-01-02 15:04:05",
	time.RFC3339,
}

func parseStravaTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, l := range stravaLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (Strava) Extract(ctx context.Context, path string, emit func(Record) error) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer zr.Close()
	var entry *zip.File
	for _, f := range zr.File {
		if f.Name == "activities.csv" || strings.HasSuffix(f.Name, "/activities.csv") {
			entry = f
			break
		}
	}
	if entry == nil {
		return fmt.Errorf("activities.csv not found")
	}
	rc, err := entry.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	r := csv.NewReader(rc)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return err
	}
	// Strava's header repeats some names (e.g. two "Distance" columns); the first wins.
	col := map[string]int{}
	for i, h := range header {
		h = strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))
		if _, ok := col[h]; !ok {
			col[h] = i
		}
	}
	get := func(row []string, name string) string {
		if i, ok := col[name]; ok && i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("activities.csv row %d: %w", n, err)
		}
		id := get(row, "Activity ID")
		if id == "" {
			id = fmt.Sprintf("row:%d", n)
		}
		typ, name := get(row, "Activity Type"), get(row, "Activity Name")
		it := &Item{
			Kind:       "activity",
			ExternalID: id,
			Time:       parseStravaTime(get(row, "Activity Date")),
			Title:      strings.TrimSpace(typ + ": " + name),
			Body:       get(row, "Activity Description"),
			Locator:    fmt.Sprintf("zip:%s#row=%d", entry.Name, n),
			Meta: map[string]any{
				"type":         typ,
				"elapsed_time": get(row, "Elapsed Time"),
				"distance":     get(row, "Distance"),
				"gear":         get(row, "Activity Gear"),
				"filename":     get(row, "Filename"),
			},
		}
		if err := emit(Record{Item: it}); err != nil {
			return err
		}
	}
}
