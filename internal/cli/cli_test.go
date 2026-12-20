package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/baldur/muninn/internal/fixtures"
)

// End to end on a throwaway vault with invented data.

const mboxA = `From a@xxx Mon Jan 01 10:00:00 +0000 2018
Message-ID: <a1@example.com>
Date: Mon, 1 Jan 2018 10:00:00 +0000
From: Ada Example <ada@example.com>
Subject: Hello

one

From a@xxx Mon Jan 01 10:00:00 +0000 2018
Message-ID: <a2@example.com>
References: <a1@example.com>
Date: Sat, 5 May 2012 10:00:00 +0000
From: Ada Example <ada@example.com>
Subject: Re: Hello

two
`

// A later export of the same account: one message seen before, one new.
const mboxB = `From a@xxx Mon Jan 01 10:00:00 +0000 2018
Message-ID: <a2@example.com>
References: <a1@example.com>
Date: Sat, 5 May 2012 10:00:00 +0000
From: Ada Example <ada@example.com>
Subject: Re: Hello

two

From a@xxx Mon Jan 01 10:00:00 +0000 2018
Message-ID: <a3@example.com>
Date: Fri, 1 Mar 2024 10:00:00 +0000
From: Bo Sample <bo@example.com>
Subject: New thing

three
`

func run(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := Run(args, &out, &errb); code != 0 {
		t.Fatalf("muninn %s: exit %d: %s", strings.Join(args, " "), code, errb.String())
	}
	return out.String()
}

func TestEndToEnd(t *testing.T) {
	v := filepath.Join(t.TempDir(), "vault")
	run(t, "init", "--vault", v)
	inbox := filepath.Join(v, "inbox")

	if out := run(t, "sources", "--vault", v); !strings.Contains(out, "nothing gathered yet") {
		t.Errorf("empty sources: %s", out)
	}
	run(t, "request", "strava", "--date", "2026-06-01", "--vault", v)

	os.WriteFile(filepath.Join(inbox, "mail.mbox"), []byte(mboxA), 0o600)
	fixtures.WriteZip(t, filepath.Join(inbox, "export_1.zip"), map[string]string{
		"activities.csv": fixtures.StravaCSV, "profile.csv": "x\n",
	})
	os.WriteFile(filepath.Join(inbox, "summaries.jsonl"),
		[]byte(`{"thread_key": "a1@example.com", "summary": "s", "importance": 2}`+"\n"+
			`{"thread_key": "zzz@example.com", "summary": "s", "importance": 2}`+"\n"), 0o600)

	out := run(t, "inbox", "--vault", v)
	for _, want := range []string{"mail.mbox", "gmail-mbox", "strava", "pilot-summaries", "3 files"} {
		if !strings.Contains(out, want) {
			t.Errorf("inbox missing %q:\n%s", want, out)
		}
	}

	out = run(t, "ingest", "--pulled", "2026-06-15", "--vault", v)
	for _, want := range []string{"→ gmail: 2 new items", "→ strava: 2 new items", "2 derivations"} {
		if !strings.Contains(out, want) {
			t.Errorf("ingest missing %q:\n%s", want, out)
		}
	}
	if out := run(t, "inbox", "--vault", v); !strings.Contains(out, "inbox is empty") {
		t.Errorf("inbox after ingest: %s", out)
	}

	// The same file again is recognised; a newer export only adds what's new.
	os.WriteFile(filepath.Join(inbox, "again.mbox"), []byte(mboxA), 0o600)
	os.WriteFile(filepath.Join(inbox, "later.mbox"), []byte(mboxB), 0o600)
	if out := run(t, "inbox", "--vault", v); !strings.Contains(out, "already gathered") {
		t.Errorf("duplicate not flagged:\n%s", out)
	}
	out = run(t, "ingest", "--pulled", "2026-08-20", "--vault", v)
	if !strings.Contains(out, "duplicate  again.mbox") || !strings.Contains(out, "1 new items, 1 already known") {
		t.Errorf("second ingest:\n%s", out)
	}

	out = run(t, "sources", "--vault", v)
	for _, want := range []string{"20 Aug 2026", "2012–2024", "3 items", "15 Jun 2026", "2019–2026", "(2 exports)"} {
		if !strings.Contains(out, want) {
			t.Errorf("sources missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "requested") {
		t.Errorf("strava request should be fulfilled:\n%s", out)
	}

	out = run(t, "coverage", "--vault", v)
	if !strings.Contains(out, "gmail") || !strings.Contains(out, "2012") || !strings.ContainsAny(out, "░▒▓█") {
		t.Errorf("coverage:\n%s", out)
	}
	if out := run(t, "coverage", "--source", "gmail", "--vault", v); !strings.Contains(out, "2018") {
		t.Errorf("monthly coverage:\n%s", out)
	}

	out = run(t, "status", "--vault", v)
	if !strings.Contains(out, "items   5 ") || !strings.Contains(out, "2 summary") || !strings.Contains(out, "1 attached to items") {
		t.Errorf("status:\n%s", out)
	}

	// Nothing the user wrote ever shows up in command output.
	all := out + run(t, "sources", "--vault", v) + run(t, "coverage", "--vault", v)
	for _, secret := range []string{"Ada", "Hello", "Morning Run", "example.com"} {
		if strings.Contains(all, secret) {
			t.Errorf("content leaked into output: %q", secret)
		}
	}
}
