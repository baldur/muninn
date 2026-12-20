# Writing a reader (adapter)

An adapter turns one kind of export into ledger records. Adapters live in
`internal/adapters/`, one file per format, and are registered in order in
`Registry` (adapters.go). The first whose `Detect` says yes wins, so
specific formats go before general ones.

## 1. Look at the structure, not the data

```sh
muninn sniff ~/Downloads/facebook-export.zip
```

`sniff` prints:
- entry counts and sizes by file type
- folder names to a limited depth (deeper names, like album names, are often personal)
- each file name reduced to its shape (`9999_aaaa.json`)
- JSON key paths with their types and counts
- CSV column names and row counts
- mail header names

It never prints values. Objects whose keys look like data (dates, addresses, names used as keys) are collapsed to a count. That makes the output safe to paste into an issue, or to hand to an AI assistant, when asking for a reader.

## 2. Write the adapter

```go
type Facebook struct{}

func (Facebook) Name() string     { return "facebook" }
func (Facebook) Provider() string { return "facebook" }

// Detect sees the file name, its first 64 KiB, and zip entry names. Keep it cheap.
func (Facebook) Detect(p *Probe) bool {
    return anyPrefix(p.ZipNames, "your_facebook_activity/")
}

// Extract streams records; it must not hold the whole export in memory.
func (Facebook) Extract(ctx context.Context, path string, emit func(Record) error) error {
    // open the zip, decode the JSON entries you understand, and for each thing:
    return emit(Record{Item: &Item{
        Provider:   "facebook",            // only if it differs from Provider()
        Kind:       "post",                // email, post, photo, event, visit, activity, ...
        ExternalID: postID,                // stable across exports: the dedupe key
        Time:       t,
        Title:      "...",
        Body:       "...",                 // the text a model or search should see
        People:     []string{...},
        Place:      "...",
        Locator:    "zip:" + entry + "#3", // where in the raw file this came from
        Meta:       map[string]any{...},   // anything else, as JSON
    }})
}
```

Rules:
- **ExternalID must be stable.** The same post in next year's export must get the same id, so the ledger adds only what's new. Prefer the provider's own id; otherwise build one from stable fields (time and title, or a hash of the content).
- **Keep everything.** Don't filter out "noise" in the adapter. Bulk mail and receipts are timeline and finance material. Label in recipes, filter at query time.
- **Never print content.** Return errors that name fields or positions, not values. The ingester writes detailed errors to the vault's log.
- **Find products by shape, not folder names.** Exports are often localised (Google Takeout names folders in the account's language).
- **Say how it was built.** If the reader was written from documentation rather than a real export, say so in its doc comment.
- **Return `ErrNoExtractor`** when you recognise a file but can't read anything in it yet. It's kept in `raw/` and `muninn reprocess` reads it later.

## 3. Test with invented data

Build a fixture in the same shape with invented values (example.com
addresses, fake names) using `fixtures.WriteZip`, and check counts, ids,
times and locators. See `takeout_test.go`. The pre-commit check refuses
real-looking email addresses.

## 4. Read what's already stored

```sh
muninn reprocess        # exports that were stored without a reader, or failed
muninn reprocess --all  # everything again; existing items are not duplicated
```

## 5. Teach the pipeline about it (optional)

If the new items deserve model work (summaries, labels), add a recipe in
`internal/work/recipes.go` and a planning rule. `planFiles` in `files.go`
is the simplest example: one item per unit, routed by what triage
measured.

## Dates: what counts as one

Set `Item.Time` only from what the export itself says. For photos and
videos, `MediaMeta` in `media.go` reads EXIF (JPEG, HEIC, TIFF, PNG, WebP)
and `ffprobe` output, falling back to a date in the file name, and records
where the date came from in `meta.date_source`. Ingest drops placeholder
dates software writes when it has none (`PlausibleTime`: the Unix,
QuickTime, Windows and FAT epochs, or more than a year ahead), so those
items count as undated instead of piling up in 1970.

## When not to write a reader

Most sources don't need one. Any zip no reader claims is unpacked
(`archive.go`), and each file inside goes through the same code as a loose
file: documents and web pages to text, photos and videos to their metadata,
data files (JSON, JSON Lines, CSV, TSV) cut into slices of whole records
that fit a local model (`records.go`), which the `records-describe` recipe
reads and dates. Write a dedicated reader only when a source is big and
regular enough that code beats a model on speed or accuracy (millions of
emails, location history), or when the files are binary (Garmin `.fit`,
kept as `file` items until something reads them).
