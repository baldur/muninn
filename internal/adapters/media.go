package adapters

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MediaMeta is what a photo or video file says about itself: when, where,
// with what. Read by code from the file's own metadata, never by a model.
type MediaMeta struct {
	Time       time.Time
	DateSource string // exif, quicktime, container, filename; empty when unknown
	HasZone    bool   // Time carries the camera's UTC offset
	Lat, Lon   float64
	HasGPS     bool
	Make       string
	Model      string
	Duration   float64 // seconds, videos
}

func (m MediaMeta) apply(it *Item) {
	if !m.Time.IsZero() {
		it.Time = m.Time
		it.Meta["date_source"] = m.DateSource
		if !m.HasZone {
			it.Meta["date_local"] = true // wall-clock time where it was taken; zone unknown
		}
	}
	if m.HasGPS {
		it.Place = fmt.Sprintf("%.5f,%.5f", m.Lat, m.Lon)
	}
	if cam := strings.TrimSpace(strings.TrimSpace(m.Make) + " " + strings.TrimSpace(m.Model)); cam != "" {
		it.Meta["camera"] = cam
	}
	if m.Duration > 0 {
		it.Meta["duration_s"] = int(m.Duration + 0.5)
	}
}

// ---- photos: EXIF ----

// exifMaxScan is how much of a file is searched for an EXIF block. JPEG
// puts it first; HEIC keeps it near the start in practice.
const exifMaxScan = 4 << 20

// imageMeta reads EXIF from a JPEG, HEIC, TIFF, PNG or WebP, falling back
// to a date in the file name (IMG_20190612_143310.jpg).
func imageMeta(path string) MediaMeta {
	var m MediaMeta
	if f, err := os.Open(path); err == nil {
		b, _ := io.ReadAll(io.LimitReader(f, exifMaxScan))
		f.Close()
		if tiff := findTIFF(b); tiff != nil {
			m = parseEXIF(tiff)
		}
	}
	if m.Time.IsZero() {
		if t, ok := dateFromName(path); ok {
			m.Time, m.DateSource = t, "filename"
		}
	}
	return m
}

// findTIFF returns the TIFF structure holding EXIF data.
func findTIFF(b []byte) []byte {
	if isTIFFHeader(b) {
		return b // TIFF, DNG and other raw formats are TIFF files
	}
	if len(b) > 4 && b[0] == 0xFF && b[1] == 0xD8 { // JPEG: walk segments to APP1 "Exif"
		i := 2
		for i+4 <= len(b) && b[i] == 0xFF {
			marker := b[i+1]
			if marker == 0xDA || marker == 0xD9 { // image data starts; no EXIF after this
				break
			}
			n := int(binary.BigEndian.Uint16(b[i+2:]))
			seg := i + 4
			if marker == 0xE1 && seg+6 <= len(b) && bytes.Equal(b[seg:seg+6], []byte("Exif\x00\x00")) {
				end := min(i+2+n, len(b))
				return b[seg+6 : end]
			}
			i += 2 + n
		}
	}
	// HEIC, PNG (eXIf), WebP: find "Exif\0\0" followed by a TIFF header,
	// or a bare TIFF header right after an "Exif" box/chunk name.
	for off := 0; off < len(b); {
		j := bytes.Index(b[off:], []byte("Exif"))
		if j < 0 {
			break
		}
		k := off + j + 4
		for _, skip := range []int{2, 0, 4} {
			if k+skip+8 <= len(b) && isTIFFHeader(b[k+skip:]) {
				return b[k+skip:]
			}
		}
		off = k
	}
	return nil
}

func isTIFFHeader(b []byte) bool {
	return len(b) >= 8 && (bytes.Equal(b[:4], []byte("II*\x00")) || bytes.Equal(b[:4], []byte("MM\x00*")))
}

type tiffReader struct {
	b  []byte
	bo binary.ByteOrder
}

type ifdEntry struct {
	typ   uint16
	count uint32
	raw   []byte // the 4-byte value/offset field
}

func (r tiffReader) ifd(off uint32) map[uint16]ifdEntry {
	out := map[uint16]ifdEntry{}
	if int(off)+2 > len(r.b) {
		return out
	}
	n := int(r.bo.Uint16(r.b[off:]))
	for i := 0; i < n && i < 500; i++ {
		p := int(off) + 2 + 12*i
		if p+12 > len(r.b) {
			break
		}
		out[r.bo.Uint16(r.b[p:])] = ifdEntry{typ: r.bo.Uint16(r.b[p+2:]), count: r.bo.Uint32(r.b[p+4:]), raw: r.b[p+8 : p+12]}
	}
	return out
}

var typeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

// data returns an entry's value bytes, inline or at their offset.
func (r tiffReader) data(e ifdEntry) []byte {
	size := typeSize[e.typ] * int(e.count)
	if size <= 0 || size > 1<<16 {
		return nil
	}
	if size <= 4 {
		return e.raw[:size]
	}
	off := int(r.bo.Uint32(e.raw))
	if off+size > len(r.b) || off < 0 {
		return nil
	}
	return r.b[off : off+size]
}

func (r tiffReader) str(e ifdEntry) string {
	if e.typ != 2 {
		return ""
	}
	return strings.TrimRight(string(r.data(e)), "\x00 ")
}

func (r tiffReader) long(e ifdEntry) uint32 {
	switch e.typ {
	case 3:
		return uint32(r.bo.Uint16(e.raw))
	case 4, 9:
		return r.bo.Uint32(e.raw)
	}
	return 0
}

func (r tiffReader) rationals(e ifdEntry) []float64 {
	if e.typ != 5 {
		return nil
	}
	d := r.data(e)
	var out []float64
	for i := 0; i+8 <= len(d); i += 8 {
		num, den := r.bo.Uint32(d[i:]), r.bo.Uint32(d[i+4:])
		if den == 0 {
			return nil
		}
		out = append(out, float64(num)/float64(den))
	}
	return out
}

func parseEXIF(b []byte) MediaMeta {
	var m MediaMeta
	if !isTIFFHeader(b) {
		return m
	}
	r := tiffReader{b: b, bo: binary.LittleEndian}
	if b[0] == 'M' {
		r.bo = binary.BigEndian
	}
	ifd0 := r.ifd(r.bo.Uint32(b[4:]))
	m.Make, m.Model = r.str(ifd0[0x010F]), r.str(ifd0[0x0110])
	when, offset := r.str(ifd0[0x0132]), "" // DateTime: when the file was last changed
	if e, ok := ifd0[0x8769]; ok {
		exif := r.ifd(r.long(e))
		for _, tag := range []uint16{0x9003, 0x9004} { // DateTimeOriginal, then DateTimeDigitized
			if s := r.str(exif[tag]); validEXIFDate(s) {
				when = s
				offset = r.str(exif[map[uint16]uint16{0x9003: 0x9011, 0x9004: 0x9012}[tag]])
				break
			}
		}
	}
	if validEXIFDate(when) {
		if offset != "" {
			if t, err := time.Parse("2006:01:02 15:04:05-07:00", when+offset); err == nil {
				m.Time, m.HasZone = t, true
			}
		}
		if m.Time.IsZero() {
			if t, err := time.Parse("2006:01:02 15:04:05", when); err == nil {
				m.Time = t
			}
		}
		if !m.Time.IsZero() {
			m.DateSource = "exif"
		}
	}
	if e, ok := ifd0[0x8825]; ok {
		gps := r.ifd(r.long(e))
		lat, lon := r.rationals(gps[2]), r.rationals(gps[4])
		if len(lat) == 3 && len(lon) == 3 {
			m.Lat = lat[0] + lat[1]/60 + lat[2]/3600
			m.Lon = lon[0] + lon[1]/60 + lon[2]/3600
			if r.str(gps[1]) == "S" {
				m.Lat = -m.Lat
			}
			if r.str(gps[3]) == "W" {
				m.Lon = -m.Lon
			}
			m.HasGPS = (m.Lat != 0 || m.Lon != 0) && m.Lat >= -90 && m.Lat <= 90 && m.Lon >= -180 && m.Lon <= 180
		}
	}
	return m
}

func validEXIFDate(s string) bool {
	return len(s) >= 19 && !strings.HasPrefix(s, "0000") && s[4] == ':'
}

// ---- videos: ffprobe ----

// videoMeta asks ffprobe (part of ffmpeg) for a video's creation time,
// location, camera and length. Without ffprobe only the file name is used.
func videoMeta(ctx context.Context, path string) (MediaMeta, bool) {
	var m MediaMeta
	bin, err := exec.LookPath("ffprobe")
	if err != nil {
		if t, ok := dateFromName(path); ok {
			m.Time, m.DateSource = t, "filename"
		}
		return m, false
	}
	out, err := exec.CommandContext(ctx, bin, "-v", "quiet", "-print_format", "json", "-show_format", "-show_streams", path).Output()
	if err == nil {
		m = parseFFprobe(out)
	}
	if m.Time.IsZero() {
		if t, ok := dateFromName(path); ok {
			m.Time, m.DateSource = t, "filename"
		}
	}
	return m, true
}

func parseFFprobe(out []byte) MediaMeta {
	var m MediaMeta
	var doc struct {
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			Tags map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return m
	}
	tags := map[string]string{}
	for _, s := range doc.Streams {
		for k, v := range s.Tags {
			tags[strings.ToLower(k)] = v
		}
	}
	for k, v := range doc.Format.Tags { // container tags win over stream tags
		tags[strings.ToLower(k)] = v
	}
	m.Duration, _ = strconv.ParseFloat(doc.Format.Duration, 64)
	// Apple's creationdate keeps the local offset; creation_time is UTC.
	if s := tags["com.apple.quicktime.creationdate"]; s != "" {
		for _, layout := range []string{"2006-01-02T15:04:05-0700", time.RFC3339} {
			if t, err := time.Parse(layout, s); err == nil && PlausibleTime(t) {
				m.Time, m.HasZone, m.DateSource = t, true, "quicktime"
				break
			}
		}
	}
	if m.Time.IsZero() {
		if t, err := time.Parse(time.RFC3339Nano, tags["creation_time"]); err == nil && PlausibleTime(t) {
			m.Time, m.HasZone, m.DateSource = t, true, "container"
		}
	}
	for _, k := range []string{"com.apple.quicktime.location.iso6709", "location", "location-eng"} {
		if lat, lon, ok := parseISO6709(tags[k]); ok {
			m.Lat, m.Lon, m.HasGPS = lat, lon, true
			break
		}
	}
	m.Make = firstNonEmpty(tags["com.apple.quicktime.make"], tags["make"], tags["com.android.manufacturer"])
	m.Model = firstNonEmpty(tags["com.apple.quicktime.model"], tags["model"], tags["com.android.model"])
	return m
}

var reISO6709 = regexp.MustCompile(`^([+-]\d+(?:\.\d+)?)([+-]\d+(?:\.\d+)?)`)

func parseISO6709(s string) (float64, float64, bool) {
	g := reISO6709.FindStringSubmatch(strings.TrimSpace(s))
	if g == nil {
		return 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(g[1], 64)
	lon, err2 := strconv.ParseFloat(g[2], 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 || (lat == 0 && lon == 0) {
		return 0, 0, false
	}
	return lat, lon, true
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			return strings.TrimSpace(x)
		}
	}
	return ""
}

// ---- dates in file names ----

// Phones and cameras put the time in the name: IMG_20190612_143310.jpg,
// PXL_20230101_120000123.mp4, "2019-06-12 14.33.10.jpg",
// "Screenshot 2019-06-12 at 14.33.10.png".
var (
	reNameDateTime = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)\d{2})[-_.]?(\d{2})[-_.]?(\d{2})(?:[ _T-]|\s*at\s*)(\d{2})[-_.:]?(\d{2})[-_.:]?(\d{2})`)
	reNameDate     = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)\d{2})[-_.](\d{2})[-_.](\d{2})(?:[^0-9]|$)`)
)

func dateFromName(path string) (time.Time, bool) {
	name := path
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		name = path[i+1:]
	}
	if g := reNameDateTime.FindStringSubmatch(name); g != nil {
		if t, ok := mkDate(g[1], g[2], g[3], g[4], g[5], g[6]); ok {
			return t, true
		}
	}
	if g := reNameDate.FindStringSubmatch(name); g != nil {
		return mkDate(g[1], g[2], g[3], "12", "00", "00")
	}
	return time.Time{}, false
}

func mkDate(y, mo, d, h, mi, s string) (time.Time, bool) {
	n := func(x string) int { v, _ := strconv.Atoi(x); return v }
	t := time.Date(n(y), time.Month(n(mo)), n(d), n(h), n(mi), n(s), 0, time.UTC)
	// Reject what normalisation would have rolled over (month 13, 31 June, 25:00).
	if t.Year() != n(y) || int(t.Month()) != n(mo) || t.Day() != n(d) || t.Hour() != n(h) || !PlausibleTime(t) {
		return time.Time{}, false
	}
	return t, true
}

// PlausibleTime rejects the placeholder dates software writes when it has
// none: the Unix epoch (1970-01-01), QuickTime's (1904-01-01), Windows'
// (1601-01-01), the zero time, and anything more than a year from now.
func PlausibleTime(t time.Time) bool {
	if t.IsZero() {
		return false
	}
	u := t.UTC()
	for _, epoch := range []time.Time{
		time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC), // FAT/zip "no date"
	} {
		if d := u.Sub(epoch); d > -15*time.Hour && d < 15*time.Hour { // within a time-zone offset of it
			return false
		}
	}
	return u.Year() > 1800 && u.Before(time.Now().AddDate(1, 0, 0))
}
