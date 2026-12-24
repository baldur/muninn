package work

import (
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// ownerID recognises the archive's owner among senders and "people": by an
// address in owner_emails (with or without a +tag), or by their name, which
// mail writes many ways ("Pat Owner", "Owner, Pat", "Pat Q Owner", with or
// without accents). A name settles it even from an address the owner forgot
// to list, so a few remembered addresses go a long way.
type ownerID struct {
	addrs map[string]bool
	name  []string // the owner's name as folded words; empty when unknown
}

func newOwner(name string, emails []string) ownerID {
	o := ownerID{addrs: map[string]bool{}}
	for _, e := range emails {
		if a := plainAddr(e); a != "" {
			o.addrs[a] = true
		}
	}
	o.name = words(name)
	return o
}

// plainAddr lower-cases an address and drops a +tag from its local part
// (pat+shop@example.com is pat@example.com).
func plainAddr(a string) string {
	a = strings.ToLower(strings.TrimSpace(a))
	at := strings.LastIndex(a, "@")
	if at < 0 {
		return a
	}
	local, domain := a[:at], a[at:]
	if i := strings.Index(local, "+"); i > 0 {
		local = local[:i]
	}
	return local + domain
}

var fold = transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)

// words splits text into lower-case words without accents; the letters
// that don't decompose (ð, þ, æ, ø, ß) are spelled out.
func words(s string) []string {
	s, _, _ = transform.String(fold, strings.ToLower(s))
	s = strings.NewReplacer("ð", "d", "þ", "th", "æ", "ae", "ø", "o", "ß", "ss", "ł", "l").Replace(s)
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func (o ownerID) known() bool { return len(o.addrs) > 0 || len(o.name) > 0 }

// addr: a bare address is one of the owner's.
func (o ownerID) addr(a string) bool { return a != "" && o.addrs[plainAddr(a)] }

// is: a sender or person ("Name <address>", a bare address or a bare name)
// is the owner. A name matches when every word of the owner's name is in
// it, in any order; one word alone ("Pat") is not enough.
func (o ownerID) is(p string) bool {
	if o.addr(AddrOf(p)) || o.addr(p) {
		return true
	}
	if len(o.name) < 2 {
		return false
	}
	have := map[string]bool{}
	for _, w := range words(p) {
		have[w] = true
	}
	for _, w := range o.name {
		if !have[w] {
			return false
		}
	}
	return true
}
