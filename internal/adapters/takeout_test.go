package adapters

import (
	"path/filepath"
	"testing"

	"github.com/baldur/muninn/internal/fixtures"
)

// A synthetic Takeout part. Folder names are deliberately localised
// (Icelandic) to prove products are found by file shape.
func TestTakeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "takeout-20261201T000000Z-001.zip")
	fixtures.WriteZip(t, path, map[string]string{
		"Takeout/archive_browser.html": "<html></html>",
		"Takeout/Póstur/Allur póstur.mbox": "From x@xxx Mon Jan 01 10:00:00 +0000 2018\n" +
			"Message-ID: <t1@example.com>\nDate: Mon, 1 Jan 2018 10:00:00 +0000\nFrom: Ada <ada@example.com>\nSubject: Hi\n\nhello\n",
		"Takeout/Chrome/History.json": `{"Browser History": [
			{"title": "Invented page", "url": "https://example.com/a", "time_usec": 1559552400000000, "page_transition": "LINK"},
			{"title": "Another", "url": "https://example.com/b", "time_usec": 1559556000000000}]}`,
		"Takeout/YouTube og YouTube Music/saga/watch-history.json": `[
			{"header": "YouTube", "title": "Watched An invented video", "titleUrl": "https://www.youtube.com/watch?v=x",
			 "subtitles": [{"name": "Invented Channel"}], "time": "2019-06-03T09:00:00.123Z", "products": ["YouTube"]}]`,
		"Takeout/Mín virkni/Leit/MyActivity.json": `[
			{"header": "Search", "title": "Searched for invented thing", "time": "2020-01-01T10:00:00Z", "products": ["Search"]},
			{"header": "Search", "title": "Searched for another", "time": "2020-01-02T10:00:00Z", "products": ["Search"]}]`,
		"Takeout/Staðsetningarferill/Semantic Location History/2019/2019_JUNE.json": `{"timelineObjects": [
			{"placeVisit": {"location": {"name": "Invented Cafe", "address": "1 Example St", "placeId": "P1", "latitudeE7": 641466000, "longitudeE7": -219426000},
			  "duration": {"startTimestamp": "2019-06-03T09:00:00Z", "endTimestamp": "2019-06-03T10:00:00Z"}}},
			{"activitySegment": {"activityType": "WALKING", "distance": 1200,
			  "duration": {"startTimestampMs": "1559556000000", "endTimestampMs": "1559557000000"},
			  "startLocation": {"latitudeE7": 641466000, "longitudeE7": -219426000}, "endLocation": {"latitudeE7": 641500000, "longitudeE7": -219400000}}}]}`,
		"Takeout/Dagatal/Invented Calendar.ics": "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:ev1@example.com\r\nDTSTART;TZID=Atlantic/Reykjavik:20190815T090000\r\n" +
			"DTEND;TZID=Atlantic/Reykjavik:20190815T170000\r\nSUMMARY:Moving day\\, invented\r\nLOCATION:Example Street\r\n" +
			"DESCRIPTION:A long description that is folded\r\n  onto two lines\r\nBEGIN:VALARM\r\nSUMMARY:not the event\r\nEND:VALARM\r\nEND:VEVENT\r\n" +
			"BEGIN:VEVENT\r\nUID:ev2@example.com\r\nDTSTART;VALUE=DATE:20200101\r\nSUMMARY:All day\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
		"Takeout/Google Myndir/Invented Album/IMG_0001.jpg":                              "jpegbytes",
		"Takeout/Google Myndir/Invented Album/IMG_0001.jpg.json":                         `{"title": "IMG_0001.jpg", "photoTakenTime": {"timestamp": "1559552400"}, "geoData": {"latitude": 64.1466, "longitude": -21.9426}, "people": [{"name": "Ada Example"}]}`,
		"Takeout/Google Myndir/Photos from 2019/IMG_0001.jpg.supplemental-metadata.json": `{"title": "IMG_0001.jpg", "photoTakenTime": {"timestamp": "1559552400"}}`,
		"Takeout/Google Myndir/Invented Album/metadata.json":                             `{"title": "Invented Album", "description": ""}`,
	})
	a, err := Detect(path)
	if err != nil || a.Name() != "google-takeout" {
		t.Fatalf("detect: %v %v", a, err)
	}
	recs := extractAll(t, a, path)
	count := map[string]int{}
	byProvider := map[string]*Item{}
	for _, r := range recs {
		count[r.Item.Provider+"/"+r.Item.Kind]++
		byProvider[r.Item.Provider+"/"+r.Item.Kind] = r.Item
	}
	want := map[string]int{
		"gmail/email": 1, "chrome/web-visit": 2, "youtube/video-watch": 1, "google-activity/activity": 2,
		"google-location/place-visit": 1, "google-location/trip": 1, "google-calendar/event": 2,
		"google-photos/photo": 2, // same photo in two albums: two records, one item after dedupe on external id
	}
	for k, n := range want {
		if count[k] != n {
			t.Errorf("%s: got %d, want %d (all: %v)", k, count[k], n, count)
		}
	}
	if it := byProvider["chrome/web-visit"]; it.Time.Year() != 2019 {
		t.Errorf("chrome time: %v", it.Time)
	}
	if it := byProvider["google-location/trip"]; it.Time.IsZero() || it.Meta["activity"] != "WALKING" {
		t.Errorf("trip: %+v", it)
	}
	photos := 0
	ids := map[string]bool{}
	for _, r := range recs {
		if r.Item.Kind == "photo" {
			photos++
			ids[r.Item.ExternalID] = true
			if r.Item.Locator != "zip:Takeout/Google Myndir/Invented Album/IMG_0001.jpg" && r.Item.Locator != "zip:Takeout/Google Myndir/Photos from 2019/IMG_0001.jpg" {
				t.Errorf("photo locator: %s", r.Item.Locator)
			}
		}
	}
	if len(ids) != 1 {
		t.Errorf("one photo in two albums should share an external id: %v", ids)
	}
	var moving *Item
	for _, r := range recs {
		if r.Item.Kind == "event" && r.Item.ExternalID == "ev1@example.com|" {
			moving = r.Item
		}
	}
	if moving == nil || moving.Title != "Moving day, invented" || moving.Body != "A long description that is folded onto two lines" ||
		moving.Time.Hour() != 9 || moving.Time.Location().String() != "Atlantic/Reykjavik" {
		t.Errorf("calendar event: %+v", moving)
	}
}
