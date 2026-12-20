package adapters

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// All metadata here is invented.

type tent struct {
	tag, typ uint16
	count    uint32
	data     []byte
}

func ascii(tag uint16, s string) tent { return tent{tag, 2, uint32(len(s) + 1), append([]byte(s), 0)} }

func ptr(bo binary.ByteOrder, tag uint16, off uint32) tent {
	b := make([]byte, 4)
	bo.PutUint32(b, off)
	return tent{tag, 4, 1, b}
}

func dms(bo binary.ByteOrder, tag uint16, v float64) tent {
	v = math.Abs(v)
	d := math.Floor(v)
	m := math.Floor((v - d) * 60)
	s := ((v-d)*60 - m) * 60
	b := make([]byte, 24)
	for i, x := range []struct{ n, d uint32 }{{uint32(d), 1}, {uint32(m), 1}, {uint32(s * 1000), 1000}} {
		bo.PutUint32(b[8*i:], x.n)
		bo.PutUint32(b[8*i+4:], x.d)
	}
	return tent{tag, 5, 3, b}
}

// ifdBytes lays out an IFD at off, with values that don't fit inline after it.
func ifdBytes(bo binary.ByteOrder, off uint32, es []tent) []byte {
	head := make([]byte, 2+12*len(es)+4)
	bo.PutUint16(head, uint16(len(es)))
	var data []byte
	dataOff := off + uint32(len(head))
	for i, e := range es {
		p := 2 + 12*i
		bo.PutUint16(head[p:], e.tag)
		bo.PutUint16(head[p+2:], e.typ)
		bo.PutUint32(head[p+4:], e.count)
		if len(e.data) <= 4 {
			copy(head[p+8:], e.data)
		} else {
			bo.PutUint32(head[p+8:], dataOff+uint32(len(data)))
			data = append(data, e.data...)
		}
	}
	return append(head, data...)
}

func buildTIFF(bo binary.ByteOrder, when, offset string, lat, lon float64) []byte {
	hdr := []byte("II*\x00\x00\x00\x00\x00")
	if bo == binary.BigEndian {
		hdr = []byte("MM\x00*\x00\x00\x00\x00")
	}
	exifEnts := []tent{ascii(0x9003, when)}
	if offset != "" {
		exifEnts = append(exifEnts, ascii(0x9011, offset))
	}
	exif := ifdBytes(bo, 8, exifEnts)
	gpsOff := uint32(8 + len(exif))
	ns, ew := "N", "E"
	if lat < 0 {
		ns = "S"
	}
	if lon < 0 {
		ew = "W"
	}
	gps := ifdBytes(bo, gpsOff, []tent{ascii(1, ns), dms(bo, 2, lat), ascii(3, ew), dms(bo, 4, lon)})
	ifd0Off := gpsOff + uint32(len(gps))
	ifd0 := ifdBytes(bo, ifd0Off, []tent{ascii(0x010F, "Examplecam"), ascii(0x0110, "Model 1"),
		ascii(0x0132, "2024:01:01 00:00:00"), ptr(bo, 0x8769, 8), ptr(bo, 0x8825, gpsOff)})
	bo.PutUint32(hdr[4:], ifd0Off)
	return append(append(append(hdr, exif...), gps...), ifd0...)
}

func jpegWith(tiff []byte) []byte {
	seg := append([]byte("Exif\x00\x00"), tiff...)
	b := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x04, 0x00, 0x00} // a small APP0 first
	b = append(b, 0xFF, 0xE1, byte((len(seg)+2)>>8), byte(len(seg)+2))
	b = append(b, seg...)
	return append(b, 0xFF, 0xDA, 0x00, 0x02, 0xFF, 0xD9)
}

func TestEXIF(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		data []byte
		want time.Time
		zone bool
	}{
		{"little.jpg", jpegWith(buildTIFF(binary.LittleEndian, "2016:06:17 21:04:05", "+00:00", 64.1466, -21.9426)),
			time.Date(2016, 6, 17, 21, 4, 5, 0, time.UTC), true},
		{"big.jpg", jpegWith(buildTIFF(binary.BigEndian, "2009:02:03 08:00:00", "", -33.8688, 151.2093)),
			time.Date(2009, 2, 3, 8, 0, 0, 0, time.UTC), false},
		// HEIC keeps EXIF in an item: some box bytes, "Exif\0\0", then TIFF.
		{"phone.heic", append(append([]byte("\x00\x00\x00\x18ftypheic....meta....Exif\x00\x00"), buildTIFF(binary.BigEndian, "2021:12:24 18:30:00", "-05:00", 40.7128, -74.0060)...), make([]byte, 64)...),
			time.Date(2021, 12, 24, 23, 30, 0, 0, time.UTC), true},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name)
		os.WriteFile(p, c.data, 0o644)
		m := imageMeta(p)
		if !m.Time.Equal(c.want) || m.HasZone != c.zone || m.DateSource != "exif" {
			t.Errorf("%s: time %v zone %v source %q, want %v zone %v", c.name, m.Time, m.HasZone, m.DateSource, c.want, c.zone)
		}
		if !m.HasGPS || m.Make != "Examplecam" || m.Model != "Model 1" {
			t.Errorf("%s: %+v", c.name, m)
		}
	}
	m := imageMeta(filepath.Join(dir, "little.jpg"))
	if math.Abs(m.Lat-64.1466) > 1e-3 || math.Abs(m.Lon+21.9426) > 1e-3 {
		t.Errorf("gps: %v,%v", m.Lat, m.Lon)
	}
	m = imageMeta(filepath.Join(dir, "big.jpg"))
	if m.Lat > -33 || m.Lon < 151 {
		t.Errorf("southern/eastern gps: %v,%v", m.Lat, m.Lon)
	}

	// No EXIF: a date in the name; none at all: undated.
	os.WriteFile(filepath.Join(dir, "IMG_20190612_143310.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xD9}, 0o644)
	if m := imageMeta(filepath.Join(dir, "IMG_20190612_143310.jpg")); m.DateSource != "filename" || !m.Time.Equal(time.Date(2019, 6, 12, 14, 33, 10, 0, time.UTC)) {
		t.Errorf("filename date: %+v", m)
	}
	os.WriteFile(filepath.Join(dir, "scan.png"), []byte("\x89PNG\r\n\x1a\nnothing"), 0o644)
	if m := imageMeta(filepath.Join(dir, "scan.png")); !m.Time.IsZero() {
		t.Errorf("want undated: %+v", m)
	}
	// Garbage must not panic.
	for _, b := range [][]byte{[]byte("Exif\x00\x00II*\x00\xff\xff\xff\xff"), []byte("MM\x00*\x00\x00\x00\x08\xff\xff"), {0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF}} {
		parseEXIF(findTIFF(b))
	}
}

func TestDateFromName(t *testing.T) {
	cases := map[string]string{
		"IMG_20190612_143310.jpg":               "2019-06-12 14:33:10",
		"PXL_20230101_120000123.mp4":            "2023-01-01 12:00:00",
		"VID_20101224_200102.3gp":               "2010-12-24 20:01:02",
		"2019-06-12 14.33.10.jpg":               "2019-06-12 14:33:10",
		"Screenshot 2019-06-12 at 14.33.10.png": "2019-06-12 14:33:10",
		"holiday 2015-08-01.jpg":                "2015-08-01 12:00:00",
		"DSC_0042.JPG":                          "",
		"IMG_20191332_000000.jpg":               "", // month 13
		"invoice 4022019123.pdf":                "",
	}
	for name, want := range cases {
		got := ""
		if tm, ok := dateFromName(name); ok {
			got = tm.Format("2006-01-02 15:04:05")
		}
		if got != want {
			t.Errorf("%s: got %q want %q", name, got, want)
		}
	}
}

func TestFFprobe(t *testing.T) {
	apple := []byte(`{"format": {"duration": "12.4", "tags": {"creation_time": "2019-06-12T14:33:10.000000Z",
		"com.apple.quicktime.creationdate": "2019-06-12T15:33:10+0100",
		"com.apple.quicktime.location.ISO6709": "+64.1265-021.8174+012.000/",
		"com.apple.quicktime.make": "Apple", "com.apple.quicktime.model": "Example Phone"}}, "streams": []}`)
	m := parseFFprobe(apple)
	if m.DateSource != "quicktime" || !m.Time.Equal(time.Date(2019, 6, 12, 14, 33, 10, 0, time.UTC)) || !m.HasZone {
		t.Errorf("apple time: %+v", m)
	}
	if !m.HasGPS || math.Abs(m.Lat-64.1265) > 1e-6 || math.Abs(m.Lon+21.8174) > 1e-6 || m.Duration != 12.4 || m.Make != "Apple" {
		t.Errorf("apple: %+v", m)
	}
	// Cameras with no clock set write QuickTime's epoch: that is no date.
	bogus := parseFFprobe([]byte(`{"format": {"duration": "3", "tags": {"creation_time": "1904-01-01T00:00:00.000000Z"}}, "streams": [{"tags": {}}]}`))
	if !bogus.Time.IsZero() {
		t.Errorf("1904 should be undated: %+v", bogus)
	}
	android := parseFFprobe([]byte(`{"format": {"tags": {"location": "-33.8688+151.2093/"}}, "streams": [{"tags": {"creation_time": "2020-02-02T02:02:02.000000Z"}}]}`))
	if android.DateSource != "container" || !android.HasGPS || android.Lat > -33 {
		t.Errorf("stream creation_time and location: %+v", android)
	}
}

func TestPlausibleTime(t *testing.T) {
	for _, tm := range []time.Time{
		time.Unix(0, 0), time.Unix(3600, 0), time.Date(1969, 12, 31, 19, 0, 0, 0, time.UTC),
		time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC),
		{}, time.Now().AddDate(3, 0, 0),
	} {
		if PlausibleTime(tm) {
			t.Errorf("%v should be a placeholder", tm)
		}
	}
	for _, tm := range []time.Time{time.Date(1947, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(1970, 6, 1, 0, 0, 0, 0, time.UTC), time.Now()} {
		if !PlausibleTime(tm) {
			t.Errorf("%v is a real date", tm)
		}
	}
}

// A dropped video becomes a video item: dated from ffprobe or, as here
// (not a real video), from its name.
func TestDocumentsVideo(t *testing.T) {
	p := filepath.Join(t.TempDir(), "VID_20180704_120000.mp4")
	os.WriteFile(p, []byte("not really a video"), 0o644)
	var got *Item
	if err := (Documents{}).Extract(context.Background(), p, func(r Record) error { got = r.Item; return nil }); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Kind != "video" || got.Time.Year() != 2018 || got.Meta["date_source"] != "filename" {
		t.Fatalf("video item: %+v", got)
	}
}
