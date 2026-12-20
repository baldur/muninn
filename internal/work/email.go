package work

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Email triage and packaging.

var reAutomated = regexp.MustCompile(`(?i)(no[-._]?reply|donotreply|do[-._]not[-._]reply|notifications?@|alerts?@|mailer-daemon|postmaster@|` +
	`newsletters?@|marketing@|updates?@|news@|info@|hello@|support@|service@|billing@|receipts?@|orders?@|auto-?confirm@|` +
	`ship-?confirm@|shipment|statements?@|digest@|bounces?@|automated@|automation@|reports?@|calendar-notification|` +
	`@(e|em|email|mail|mailer|news|info|marketing|notify|notifications|alerts)\.[a-z0-9-]+\.|` +
	`@(mailchimp|sendgrid|mailgun|sparkpost|amazonses|mcsv|rsgsv)\.|^message\+[a-z0-9=]+@|^(n|follow|reply|replyto)-[a-z0-9.=]{8,}@)`)

var reAddr = regexp.MustCompile(`[\w.+\-]+@[\w.\-]+`)

// AddrOf pulls the bare, lower-case address out of a From header.
func AddrOf(from string) string {
	if i := strings.LastIndex(from, "<"); i >= 0 {
		if j := strings.Index(from[i:], ">"); j > 0 {
			return strings.ToLower(strings.TrimSpace(from[i+1 : i+j]))
		}
	}
	return strings.ToLower(reAddr.FindString(from))
}

func IsAutomated(addr string) bool { return addr != "" && reAutomated.MatchString(addr) }

var quoteCuts = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\nOn .{1,250}wrote:\s*\n`),
	regexp.MustCompile(`(?i)\n-{2,}\s*Original Message\s*-{2,}\n`),
	regexp.MustCompile(`(?i)\n-{2,}\s*Forwarded message\s*-{2,}\n`),
	regexp.MustCompile(`(?is)\nFrom:\s.{1,500}?Sent:\s`),
	regexp.MustCompile(`\n_{5,}\n`),
}
var reQuotedLine = regexp.MustCompile(`(?m)^>.*\n?`)
var reWS = regexp.MustCompile(`[ \t]+`)
var reBlankLines = regexp.MustCompile(`\n{3,}`)

// StripQuotes removes quoted replies and collapses whitespace, so a thread
// isn't the same text repeated once per message.
func StripQuotes(body string) string {
	body = "\n" + strings.ReplaceAll(body, "\r\n", "\n")
	cut := len(body)
	for _, re := range quoteCuts {
		if loc := re.FindStringIndex(body); loc != nil && loc[0] < cut && loc[0] > 0 {
			cut = loc[0]
		}
	}
	body = body[:cut]
	body = reQuotedLine.ReplaceAllString(body, "")
	body = reWS.ReplaceAllString(body, " ")
	body = reBlankLines.ReplaceAllString(body, "\n\n")
	return strings.TrimSpace(body)
}

type emailInfo struct {
	ID        int64
	Thread    string
	Alt       string
	Time      time.Time
	Year      int
	Month     int
	From      string // bare address
	Automated bool
	Owner     bool
	Chars     int // after StripQuotes
	SpamTrash bool
}

type emailPart struct {
	Key   string // unit key
	Items []emailInfo
}

// splitThread keeps a thread whole unless it is too big for one model call
// even after condensing (more than ~3 item budgets, or a very long chat
// log). Then it is cut at year boundaries, and a year that is still too big
// is packed in time order into parts of about two budgets each, so no part
// is a sliver. A single message is never split: packing condenses it.
//
// Part keys are "#<year>" for a whole year, or "#<yyyy-mm>" of a part's
// first message.
func splitThread(key string, items []emailInfo, budget int) []emailPart {
	fits := func(items []emailInfo, limit int) bool {
		total := 0
		for _, it := range items {
			total += it.Chars
		}
		return total <= limit && len(items) <= 60
	}
	if len(items) <= 1 || fits(items, 3*budget) {
		return []emailPart{{Key: "thread:" + key, Items: items}}
	}
	sorted := append([]emailInfo(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Time.Before(sorted[j].Time) })

	var years []string
	byYear := map[string][]emailInfo{}
	for _, it := range sorted {
		y := "undated"
		if it.Year != 0 {
			y = fmt.Sprint(it.Year)
		}
		if _, ok := byYear[y]; !ok {
			years = append(years, y)
		}
		byYear[y] = append(byYear[y], it)
	}
	var parts []emailPart
	for _, y := range years {
		yi := byYear[y]
		if y == "undated" || fits(yi, 3*budget) {
			parts = append(parts, emailPart{Key: "thread:" + key + "#" + y, Items: yi})
			continue
		}
		var cur []emailInfo
		size := 0
		flush := func() {
			if len(cur) == 0 {
				return
			}
			label := fmt.Sprintf("%s-%02d", y, cur[0].Month)
			for _, p := range parts { // two parts starting the same month
				if p.Key == "thread:"+key+"#"+label {
					label = fmt.Sprintf("%s-%02d-%02d", y, cur[0].Month, cur[0].Time.Day())
				}
			}
			parts = append(parts, emailPart{Key: "thread:" + key + "#" + label, Items: cur})
			cur, size = nil, 0
		}
		for _, it := range yi {
			if len(cur) > 0 && (size+it.Chars > 2*budget || len(cur) >= 40) {
				flush()
			}
			cur = append(cur, it)
			size += it.Chars
		}
		flush()
	}
	return parts
}

// EmailProfile is what triage measured about one unit. Content-free.
type EmailProfile struct {
	Messages   int  `json:"messages"`
	OwnerMsgs  int  `json:"owner_msgs"`
	Humans     int  `json:"humans"`    // distinct non-automated senders other than the owner
	Automated  int  `json:"automated"` // messages from automated senders
	Chars      int  `json:"chars"`     // after quote stripping
	SpanDays   int  `json:"span_days"`
	Part       bool `json:"part"` // one slice of a longer thread
	OwnerKnown bool `json:"owner_known"`
}

func profileEmail(p emailPart, ownerKnown bool) EmailProfile {
	pr := EmailProfile{Messages: len(p.Items), OwnerKnown: ownerKnown, Part: strings.Contains(p.Key, "#")}
	humans := map[string]bool{}
	var first, last time.Time
	for _, it := range p.Items {
		pr.Chars += it.Chars
		switch {
		case it.Owner:
			pr.OwnerMsgs++
		case it.Automated:
			pr.Automated++
		case it.From != "":
			humans[it.From] = true
		}
		if !it.Time.IsZero() {
			if first.IsZero() || it.Time.Before(first) {
				first = it.Time
			}
			if it.Time.After(last) {
				last = it.Time
			}
		}
	}
	pr.Humans = len(humans)
	if !first.IsZero() {
		pr.SpanDays = int(last.Sub(first).Hours() / 24)
	}
	return pr
}

// routeEmail picks the recipe and a priority for one unit.
func routeEmail(pr EmailProfile, budget int) (string, int) {
	if pr.OwnerMsgs == 0 && pr.Humans == 0 {
		return "email-bulk", 0
	}
	recipe := "email-conversation"
	if pr.Chars > budget {
		recipe = "email-long"
	}
	prio := min(pr.Messages, 10)
	if pr.OwnerMsgs > 0 {
		prio += 10 // the user took part: the most telling mail
	}
	return recipe, prio
}

// renderedMessage is one message ready to be packed into an item file.
type renderedMessage struct {
	Date, From, Subject string
	Body                string
	Attachments         []string
}

// packThread renders a thread into at most budget characters. Long threads
// are condensed by giving every message a fair share of the space (short
// messages keep all their text, long ones are cut to excerpts), and very
// many messages keep the first few and the most recent. Returns the text
// and whether anything was cut.
func packThread(header string, msgs []renderedMessage, budget int) (string, bool) {
	render := func(m renderedMessage, body string) string {
		s := fmt.Sprintf("--- %s  From: %s\n", m.Date, m.From)
		if m.Subject != "" {
			s += "Subject: " + m.Subject + "\n"
		}
		if len(m.Attachments) > 0 {
			s += "Attachments: " + strings.Join(m.Attachments, "; ") + "\n"
		}
		return s + body + "\n"
	}
	full := header
	for _, m := range msgs {
		full += render(m, m.Body)
	}
	if len(full) <= budget {
		return full, false
	}

	// Too many messages to show at all: keep the first 3 and as many recent ones as fit at ~250 chars each.
	omitted := 0
	if per := (budget - len(header)) / max(len(msgs), 1); per < 250 && len(msgs) > 6 {
		keep := max((budget-len(header))/250, 6)
		if keep < len(msgs) {
			omitted = len(msgs) - keep
			msgs = append(append([]renderedMessage{}, msgs[:3]...), msgs[len(msgs)-(keep-3):]...)
		}
	}
	overhead := len(header) + 60
	for _, m := range msgs {
		overhead += len(render(m, ""))
	}
	avail := budget - overhead
	if avail < 0 {
		avail = 0
	}
	// Water-filling: find the largest cap c with sum(min(len, c)) <= avail.
	lo, hi := 0, 0
	for _, m := range msgs {
		hi = max(hi, len(m.Body))
	}
	fits := func(c int) bool {
		s := 0
		for _, m := range msgs {
			s += min(len(m.Body), c) + 4
		}
		return s <= avail
	}
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	var b strings.Builder
	b.WriteString(header)
	for i, m := range msgs {
		if omitted > 0 && i == 3 {
			fmt.Fprintf(&b, "[… %d messages omitted …]\n", omitted)
		}
		body := m.Body
		if len(body) > lo {
			body = cutAtRune(body, lo) + " […]"
		}
		b.WriteString(render(m, body))
	}
	out := b.String()
	if len(out) > budget { // safety net for rounding
		out = cutAtRune(out, budget-4) + " […]"
	}
	return out, true
}

func cutAtRune(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

func peopleList(raw string) []string {
	var p []string
	_ = json.Unmarshal([]byte(raw), &p)
	return p
}
