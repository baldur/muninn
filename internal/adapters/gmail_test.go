package adapters

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A synthetic Gmail mbox. Every person and address here is invented.
const fixtureMbox = `From 1700000000000000001@xxx Mon Jan 01 10:00:00 +0000 2018
X-GM-THRID: 1700000000000000001
X-Gmail-Labels: Inbox,Important
Message-ID: <first@example.com>
Date: Mon, 1 Jan 2018 10:00:00 +0000
From: Ada Example <ada@example.com>
To: Test Owner <owner@example.org>
Subject: Plans for the summer

Shall we go hiking in July?
>From the mountains, with love.

From 1700000000000000002@xxx Tue Jan 02 11:00:00 +0000 2018
X-GM-THRID: 1700000000000000001
X-Gmail-Labels: Sent
Message-ID: <second@example.org>
In-Reply-To: <first@example.com>
References: <first@example.com>
Date: Tue, 2 Jan 2018 11:00:00 +0000
From: Test Owner <owner@example.org>
To: Ada Example <ada@example.com>, Bo Sample <bo@example.com>
Subject: =?UTF-8?Q?Re:_Plans_for_the_summer_=E2=98=80?=
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="BOUND"

--BOUND
Content-Type: text/html; charset=utf-8
Content-Transfer-Encoding: quoted-printable

<html><head><style>p{}</style></head><body><p>Yes =E2=80=93 July works.</p><p>=
See the map.</p></body></html>
--BOUND
Content-Type: application/pdf; name="map.pdf"
Content-Disposition: attachment; filename="map.pdf"
Content-Transfer-Encoding: base64

JVBERi0xLjQK
--BOUND--

From 1700000000000000003@xxx Wed Mar 03 12:00:00 +0000 2010
Message-ID: <chat1@example.com>
Date: Wed, 3 Mar 2010 12:00:00 +0000
From: Bo Sample <Bo@Example.com>
Subject: Chat with Bo Sample
Content-Type: text/plain; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

Hall=F3!

From 1700000000000000004@xxx Thu Apr 04 12:00:00 +0000 2011
Date: Thu, 4 Apr 2011 12:00:00 +0000
From: Cy Placeholder <cy@example.com>
Subject: Fwd: Re: No message id here

hello
`

func writeFixture(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func extractAll(t *testing.T, a Adapter, path string) []Record {
	t.Helper()
	var recs []Record
	if err := a.Extract(context.Background(), path, func(r Record) error {
		recs = append(recs, r)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return recs
}

func TestGmailMbox(t *testing.T) {
	path := writeFixture(t, "All mail.mbox", fixtureMbox)
	a, err := Detect(path)
	if err != nil || a.Name() != "gmail-mbox" {
		t.Fatalf("detect: %v %v", a, err)
	}
	recs := extractAll(t, a, path)
	if len(recs) != 4 {
		t.Fatalf("want 4 messages, got %d", len(recs))
	}
	first, second, chat, noID := recs[0].Item, recs[1].Item, recs[2].Item, recs[3].Item

	if first.ExternalID != "first@example.com" || first.Title != "Plans for the summer" || first.Time.Year() != 2018 {
		t.Errorf("first: %+v", first)
	}
	if !strings.Contains(first.Body, "\nFrom the mountains") {
		t.Errorf("mboxrd >From not unescaped: %q", first.Body)
	}
	if first.ThreadKey != "first@example.com" || first.AltKey != "subj:plans for the summer" {
		t.Errorf("first keys: %q %q", first.ThreadKey, first.AltKey)
	}
	if first.Locator != "offset:0" {
		t.Errorf("locator: %q", first.Locator)
	}

	if second.Title != "Re: Plans for the summer ☀" {
		t.Errorf("encoded subject: %q", second.Title)
	}
	if second.ThreadKey != "first@example.com" || second.AltKey != "first@example.com" {
		t.Errorf("reply keys: %q %q", second.ThreadKey, second.AltKey)
	}
	if !strings.Contains(second.Body, "Yes – July works.") || strings.Contains(second.Body, "<p>") || strings.Contains(second.Body, "p{}") {
		t.Errorf("html body: %q", second.Body)
	}
	atts, _ := second.Meta["attachments"].([]map[string]any)
	if len(atts) != 1 || atts[0]["name"] != "map.pdf" || atts[0]["size"] != 9 {
		t.Errorf("attachments: %v", second.Meta["attachments"])
	}
	if len(second.People) != 3 {
		t.Errorf("people: %v", second.People)
	}

	if chat.ThreadKey != "gchat:bo@example.com" {
		t.Errorf("gchat key: %q", chat.ThreadKey)
	}
	if chat.Body != "Halló!" {
		t.Errorf("latin-1 body: %q", chat.Body)
	}

	if !strings.HasPrefix(noID.ExternalID, "sha:") || noID.AltKey != "subj:no message id here" {
		t.Errorf("no-id message: %q %q", noID.ExternalID, noID.AltKey)
	}
}

func TestPilotSummaries(t *testing.T) {
	path := writeFixture(t, "summaries.jsonl",
		`{"thread_key": "first@example.com", "summary": "Invented.", "importance": 3}`+"\n"+
			`{"thread_key": "gchat:bo@example.com", "summary": "Invented too.", "importance": 1}`+"\n")
	a, err := Detect(path)
	if err != nil || a.Name() != "pilot-summaries" {
		t.Fatalf("detect: %v %v", a, err)
	}
	recs := extractAll(t, a, path)
	if len(recs) != 2 || recs[0].Deriv.TargetKey != "thread:first@example.com" || recs[0].Deriv.PromptVersion != "pilot-v1" {
		t.Fatalf("records: %+v", recs)
	}
}
