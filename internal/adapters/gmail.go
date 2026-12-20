package adapters

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"regexp"
	"strings"

	"golang.org/x/text/encoding/htmlindex"
)

// GmailMbox reads a Gmail mbox (Takeout's "All mail Including Spam and
// Trash.mbox"). One item per message. Nothing is filtered out: bulk mail,
// receipts and alerts are kept and can be tagged later, because receipts
// and statements are timeline and finance material.
//
// Thread keys reproduce the my_google_life pilot so its summaries attach:
// ThreadKey is the pilot's "clean" key (clean_and_rethread.py), AltKey its
// first-pass key (preprocess_mbox.py).
type GmailMbox struct{}

func (GmailMbox) Name() string     { return "gmail-mbox" }
func (GmailMbox) Provider() string { return "gmail" }

func (GmailMbox) Detect(p *Probe) bool {
	if !strings.HasSuffix(p.Name, ".mbox") && !bytes.HasPrefix(p.Head, []byte("From ")) {
		return false
	}
	return bytes.HasPrefix(p.Head, []byte("From ")) &&
		(bytes.Contains(p.Head, []byte("\nX-GM-THRID:")) || bytes.Contains(p.Head, []byte("\nX-Gmail-Labels:")) ||
			strings.HasSuffix(p.Name, ".mbox"))
}

const maxBody = 1 << 20 // keep at most 1 MiB of text per message

func (g GmailMbox) Extract(ctx context.Context, path string, emit func(Record) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractMbox(ctx, f, "", emit)
}

// extractMbox streams messages from r. locPrefix is prepended to locators
// when the mailbox sits inside a zip ("zip:<entry>#").
func extractMbox(ctx context.Context, r io.Reader, locPrefix string, emit func(Record) error) error {
	return splitMbox(r, func(offset int64, msg []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		it, err := parseMessage(msg)
		if err != nil {
			// A broken message is recorded, not fatal: it still counts for coverage.
			it = &Item{Kind: "email", Meta: map[string]any{"parse_error": true}}
			it.ExternalID = "sha:" + shortHash(msg)
		}
		it.Provider = "gmail"
		it.Locator = fmt.Sprintf("%soffset:%d", locPrefix, offset)
		return emit(Record{Item: it})
	})
}

// splitMbox calls fn for each message in an mboxrd/mboxo stream with the
// byte offset of its "From " line.
func splitMbox(r io.Reader, fn func(offset int64, msg []byte) error) error {
	br := bufio.NewReaderSize(r, 1<<20)
	var (
		cur    bytes.Buffer
		start  int64 = -1
		pos    int64
		prevNL = true // start of file counts as after a blank line
	)
	flush := func() error {
		if start < 0 {
			return nil
		}
		b := cur.Bytes()
		b = bytes.TrimSuffix(b, []byte("\n")) // the separator newline before the next From
		err := fn(start, append([]byte(nil), b...))
		cur.Reset()
		return err
	}
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			isFrom := bytes.HasPrefix(line, []byte("From ")) && prevNL
			if isFrom {
				if err := flush(); err != nil {
					return err
				}
				start = pos
			} else if start >= 0 {
				// mboxrd: ">From " (any number of >) was escaped on export.
				if bytes.HasPrefix(line, []byte(">")) && bytes.HasPrefix(bytes.TrimLeft(line, ">"), []byte("From ")) {
					line = line[1:]
				}
				cur.Write(line)
			}
			pos += int64(len(line))
			trimmed := bytes.TrimRight(line, "\r\n")
			prevNL = len(trimmed) == 0
		}
		if err == io.EOF {
			return flush()
		}
		if err != nil {
			return err
		}
	}
}

var wordDecoder = &mime.WordDecoder{CharsetReader: charsetReader}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return input, nil // unknown charset: pass bytes through
	}
	return enc.NewDecoder().Reader(input), nil
}

func decodeHeader(s string) string {
	if d, err := wordDecoder.DecodeHeader(s); err == nil {
		return strings.TrimSpace(d)
	}
	return strings.TrimSpace(s)
}

func stripAngles(s string) string { return strings.Trim(strings.TrimSpace(s), "<> ") }

func parseMessage(raw []byte) (*Item, error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	h := m.Header
	it := &Item{Kind: "email", Meta: map[string]any{}}

	msgID := stripAngles(h.Get("Message-ID"))
	inReplyTo := stripAngles(h.Get("In-Reply-To"))
	var refs []string
	for _, r := range strings.Fields(h.Get("References")) {
		if r = strings.Trim(r, "<> "); r != "" {
			refs = append(refs, r)
		}
	}
	subject := decodeHeader(h.Get("Subject"))
	from := decodeHeader(h.Get("From"))

	it.ExternalID = msgID
	if it.ExternalID == "" {
		it.ExternalID = "sha:" + shortHash(raw)
	}
	it.Title = subject
	if t, err := mail.ParseDate(h.Get("Date")); err == nil {
		it.Time = t
	}
	people := []string{}
	if from != "" {
		people = append(people, from)
	}
	for _, field := range []string{"To", "Cc"} {
		if list, err := mail.ParseAddressList(h.Get(field)); err == nil {
			for _, a := range list {
				people = append(people, a.String())
			}
		}
	}
	it.People = people

	if lbl := h.Get("X-Gmail-Labels"); lbl != "" {
		var labels []string
		for _, l := range strings.Split(decodeHeader(lbl), ",") {
			if l = strings.TrimSpace(l); l != "" {
				labels = append(labels, l)
			}
		}
		it.Meta["labels"] = labels
	}
	if thr := h.Get("X-GM-THRID"); thr != "" {
		it.Meta["gm_thread_id"] = strings.TrimSpace(thr)
	}
	it.Meta["from"] = from

	// The pilot computed keys from raw (undecoded) header values.
	rawSubj, rawFrom := strings.TrimSpace(h.Get("Subject")), strings.TrimSpace(h.Get("From"))
	it.ThreadKey = pilotCleanKey(rawSubj, rawFrom, refs, inReplyTo, msgID)
	it.AltKey = pilotFirstKey(rawSubj, refs, inReplyTo, msgID)

	var atts []map[string]any
	text, htmlText := "", ""
	walkPart(textproto(h), m.Body, func(ctype, fname string, body []byte) {
		switch {
		case fname != "":
			sum := sha256.Sum256(body)
			atts = append(atts, map[string]any{"name": decodeHeader(fname), "type": ctype, "size": len(body), "sha256": hex.EncodeToString(sum[:])})
		case ctype == "text/plain" && text == "":
			text = string(body)
		case ctype == "text/html" && htmlText == "":
			htmlText = string(body)
		}
	}, 0)
	if text == "" && htmlText != "" {
		text = htmlToText(htmlText)
	}
	if len(text) > maxBody {
		text = text[:maxBody]
		it.Meta["truncated"] = true
	}
	it.Body = strings.TrimSpace(text)
	if len(atts) > 0 {
		it.Meta["attachments"] = atts
	}
	return it, nil
}

type partHeader interface{ Get(string) string }

func textproto(h mail.Header) partHeader { return h }

// walkPart decodes a MIME tree and hands each leaf (decoded, in UTF-8 for text) to fn.
func walkPart(h partHeader, body io.Reader, fn func(ctype, fname string, body []byte), depth int) {
	if depth > 10 {
		return
	}
	ctype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || ctype == "" {
		ctype, params = "text/plain", map[string]string{}
	}
	if strings.HasPrefix(ctype, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			p, err := mr.NextRawPart()
			if err != nil {
				return
			}
			walkPart(p.Header, p, fn, depth+1)
		}
	}
	data, err := io.ReadAll(io.LimitReader(decodeTransfer(h.Get("Content-Transfer-Encoding"), body), 64<<20))
	if err != nil && len(data) == 0 {
		return
	}
	fname := ""
	if _, dp, err := mime.ParseMediaType(h.Get("Content-Disposition")); err == nil {
		fname = dp["filename"]
	}
	if fname == "" {
		fname = params["name"]
	}
	if fname == "" && strings.HasPrefix(ctype, "text/") {
		if cs := params["charset"]; cs != "" && !strings.EqualFold(cs, "utf-8") && !strings.EqualFold(cs, "us-ascii") {
			if r, err := charsetReader(cs, bytes.NewReader(data)); err == nil {
				if d, err := io.ReadAll(r); err == nil {
					data = d
				}
			}
		}
	}
	if fname == "" && !strings.HasPrefix(ctype, "text/") && ctype != "message/rfc822" {
		fname = "(unnamed " + ctype + ")"
	}
	fn(ctype, fname, data)
}

func decodeTransfer(enc string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &stripWS{r: r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	}
	return r
}

// stripWS drops line breaks and spaces so base64 bodies with odd wrapping decode.
type stripWS struct{ r io.Reader }

func (s *stripWS) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	j := 0
	for i := 0; i < n; i++ {
		if c := p[i]; c != '\r' && c != '\n' && c != ' ' && c != '\t' {
			p[j] = c
			j++
		}
	}
	return j, err
}

var (
	reScript = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>`)
	reBreak  = regexp.MustCompile(`(?i)<(br|/p|/div|/tr|/li|/h[1-6])[^>]*>`)
	reTag    = regexp.MustCompile(`<[^>]+>`)
	reBlank  = regexp.MustCompile(`\n\s*\n\s*\n+`)
)

func htmlToText(s string) string {
	s = reScript.ReplaceAllString(s, "")
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return reBlank.ReplaceAllString(s, "\n\n")
}

var (
	reGchat   = regexp.MustCompile(`(?i)^chat with `)
	reSubjPre = regexp.MustCompile(`(?i)^((re|fwd?|aw|sv|tr):\s*)+`)
	reAngle   = regexp.MustCompile(`<([^>]+)>`)
)

// pilotCleanKey mirrors real_thread_key in my_google_life/clean_and_rethread.py.
func pilotCleanKey(subject, from string, refs []string, inReplyTo, msgID string) string {
	if reGchat.MatchString(subject) {
		sender := strings.ToLower(from)
		if m := reAngle.FindStringSubmatch(sender); m != nil {
			return "gchat:" + m[1]
		}
		return "gchat:" + sender
	}
	if len(refs) > 0 {
		return refs[0]
	}
	if inReplyTo != "" {
		return inReplyTo
	}
	if msgID != "" {
		return msgID
	}
	return "unknown"
}

// pilotFirstKey mirrors thread_key in my_google_life/preprocess_mbox.py.
func pilotFirstKey(subject string, refs []string, inReplyTo, msgID string) string {
	if len(refs) > 0 {
		return refs[0]
	}
	if inReplyTo != "" {
		return inReplyTo
	}
	if norm := strings.ToLower(strings.TrimSpace(reSubjPre.ReplaceAllString(subject, ""))); norm != "" {
		return "subj:" + norm
	}
	if msgID != "" {
		return msgID
	}
	return "unknown"
}

func shortHash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:12])
}
