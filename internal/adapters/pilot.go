package adapters

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
)

// PilotSummaries imports summaries.jsonl from the my_google_life pilot
// (summarize_threads.py). Each line becomes a derivation keyed by the
// pilot's thread_key; the Gmail mbox adapter gives items the same keys, so
// the summaries attach to the emails they describe.
type PilotSummaries struct{}

const pilotModel = "qwen3-next:80b-a3b-instruct-q4_K_M"

func (PilotSummaries) Name() string     { return "pilot-summaries" }
func (PilotSummaries) Provider() string { return "pilot" }

func (PilotSummaries) Detect(p *Probe) bool {
	if !strings.HasSuffix(p.Name, ".jsonl") {
		return false
	}
	line, _, _ := bytes.Cut(p.Head, []byte("\n"))
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return false
	}
	_, tk := m["thread_key"]
	_, sm := m["summary"]
	_, imp := m["importance"]
	return tk && sm && imp
}

func (PilotSummaries) Extract(ctx context.Context, path string, emit func(Record) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := sc.Bytes()
		var m struct {
			ThreadKey string `json:"thread_key"`
		}
		if json.Unmarshal(line, &m) != nil || m.ThreadKey == "" {
			continue
		}
		d := &Derivation{
			TargetKey:     "thread:" + m.ThreadKey,
			Kind:          "summary",
			Model:         pilotModel,
			PromptVersion: "pilot-v1",
			Content:       string(line),
		}
		if err := emit(Record{Deriv: d}); err != nil {
			return err
		}
	}
	return sc.Err()
}
