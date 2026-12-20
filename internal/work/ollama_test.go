package work

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOllamaRefusesRemoteHosts(t *testing.T) {
	for _, h := range []string{"http://gpu-box.local:11434", "https://ollama.example.com"} {
		if _, err := NewOllama(h, "m", "", t.TempDir()); err == nil {
			t.Errorf("%s: archive data must only go to this machine", h)
		}
	}
}

func TestOllamaEngine(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			fmt.Fprint(w, `{"models": [{"name": "textmodel:latest"}]}`)
		case "/api/chat":
			var req struct {
				Format   map[string]any `json:"format"`
				Messages []any          `json:"messages"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			if req.Format["type"] != "object" {
				t.Errorf("structured output schema not sent: %v", req.Format)
			}
			n := calls.Add(1)
			reply := `{"category": "personal", "importance": 3, "summary": "invented"}`
			if n == 1 {
				reply = `{"category": "not-a-category", "importance": 3, "summary": "invented"}` // asked again once
			}
			json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": reply}})
		}
	}))
	defer srv.Close()

	o, err := NewOllama(srv.URL, "textmodel", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	caps, err := o.Capabilities(context.Background())
	if err != nil || CheckCaps(caps) != nil {
		t.Fatalf("caps: %v %v", err, CheckCaps(caps))
	}
	r := Recipe{Name: "t", Needs: NeedsText, MinStrength: 3, Schema: []Field{
		{"category", categoryEnum}, {"importance", "number"}, {"summary", "a sentence"}}}
	m, err := PickModel(caps, r, "")
	if err != nil || m.Name != "textmodel" {
		t.Fatalf("pick: %v %v", m, err)
	}
	in := t.TempDir()
	os.WriteFile(filepath.Join(in, "u7.txt"), []byte("Email thread: invented"), 0o600)
	id, err := o.Submit(context.Background(), SubmitRequest{InputDir: in, Schema: r.SchemaJSON(), Model: m.Name, Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := o.Show(context.Background(), id)
	if task.State != "done" || task.Verdict != "accepted" || *task.Confidence >= 0.8 {
		t.Errorf("task: %+v", task)
	}
	res, err := readResults(task.Artifacts[0])
	if err != nil || res[7]["category"] != "personal" || res[7]["_error"] != "" {
		t.Errorf("results: %v %v", res, err)
	}
	if calls.Load() != 2 {
		t.Errorf("want one retry after a bad enum, got %d calls", calls.Load())
	}
}

func TestCheckReplyNamesFieldsNotValues(t *testing.T) {
	_, prob := checkReply(`{"category": "SECRET VALUE"}`, []Field{{"category", categoryEnum}})
	if prob == "" || strings.Contains(prob, "SECRET") {
		t.Errorf("problem: %q", prob)
	}
}
