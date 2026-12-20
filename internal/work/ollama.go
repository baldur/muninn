package work

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ollama runs batches directly against a local Ollama server, for people
// who don't use MachineFriends. It implements the same MF interface, so
// triage, routing, packaging and collection are identical.
//
// What you give up compared with MachineFriends: no scheduling around your
// use of the Mac (batches run when you run `muninn work run`), no second
// model checking a sample, no escalation to a stronger model. Every reply
// is still checked against the schema (enums, numbers) and asked again
// once if it doesn't fit; results are marked unchecked and get a lower
// confidence.
type Ollama struct {
	Host        string // must be this machine
	TextModel   string
	VisionModel string
	Dir         string // where results.jsonl files go (inside the vault)
	Client      *http.Client

	mu    sync.Mutex
	tasks map[string]*Task
}

const ollamaConfidence = 0.6 // schema-checked, not judged by a second model

func NewOllama(host, textModel, visionModel, dir string) (*Ollama, error) {
	if host == "" {
		host = "http://localhost:11434"
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, err
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		return nil, fmt.Errorf("ollama host %q is not this machine; muninn only sends archive data to a local server", host)
	}
	return &Ollama{Host: strings.TrimRight(host, "/"), TextModel: textModel, VisionModel: visionModel, Dir: dir,
		Client: &http.Client{Timeout: 15 * time.Minute}, tasks: map[string]*Task{}}, nil
}

// Capabilities reports the configured models as local, strength 3, so the
// recipes' model choice resolves to them.
func (o *Ollama) Capabilities(ctx context.Context) (*Caps, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", o.Host+"/api/tags", nil)
	resp, err := o.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama not reachable at %s: %w", o.Host, err)
	}
	defer resp.Body.Close()
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	json.NewDecoder(resp.Body).Decode(&tags)
	have := map[string]bool{}
	for _, m := range tags.Models {
		have[m.Name] = true
		have[strings.TrimSuffix(m.Name, ":latest")] = true
	}
	c := &Caps{ContractVersion: "1.0-ollama", TaskKinds: []string{"data_per_item"}}
	c.Worker.Running = true
	c.Privacy.LocalOnlyEnforced = true // checked in NewOllama: the host is this machine
	c.Limits.MaxItemChars = 8000
	if o.TextModel != "" {
		if !have[o.TextModel] {
			return nil, fmt.Errorf("ollama has no model %q (ollama pull %s)", o.TextModel, o.TextModel)
		}
		c.Models = append(c.Models, ModelCap{Name: o.TextModel, Model: o.TextModel, Strength: 3, Local: true})
	}
	if o.VisionModel != "" && have[o.VisionModel] {
		c.Models = append(c.Models, ModelCap{Name: o.VisionModel, Model: o.VisionModel, Strength: 3, Local: true, Vision: true, VisionOnly: true})
	}
	return c, nil
}

// Submit runs the whole batch before returning; Show then reports it done.
func (o *Ollama) Submit(ctx context.Context, r SubmitRequest) (string, error) {
	id := fmt.Sprintf("ollama-%s", time.Now().Format("20060102-150405.000"))
	fields, err := parseSchemaJSON(r.Schema)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(r.InputDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return "", err
	}
	resPath := filepath.Join(o.Dir, id+"-results.jsonl")
	out, err := os.OpenFile(resPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer out.Close()
	model := r.Model
	errorsN := 0
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		p := filepath.Join(r.InputDir, e.Name())
		row := map[string]string{"item": e.Name(), "_model": model}
		vals, err := o.item(ctx, model, r.Goal, fields, p)
		if err != nil {
			row["_error"] = err.Error()
			errorsN++
		}
		for k, v := range vals {
			row[k] = v
		}
		line, _ := json.Marshal(row)
		out.Write(append(line, '\n'))
	}
	conf := ollamaConfidence
	verdict := "accepted"
	if errorsN*2 > len(entries) {
		verdict = "uncertain"
	}
	o.mu.Lock()
	o.tasks[id] = &Task{ID: id, State: "done", Verdict: verdict, Confidence: &conf, Artifacts: []string{resPath}}
	o.mu.Unlock()
	return id, nil
}

func (o *Ollama) Show(ctx context.Context, id string) (*Task, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tasks[id]
	if !ok {
		// A batch submitted by an earlier process: its results file is all there is.
		p := filepath.Join(o.Dir, id+"-results.jsonl")
		if _, err := os.Stat(p); err != nil {
			return &Task{ID: id, State: "cancelled"}, nil
		}
		conf := ollamaConfidence
		return &Task{ID: id, State: "done", Verdict: "accepted", Confidence: &conf, Artifacts: []string{p}}, nil
	}
	return t, nil
}

func parseSchemaJSON(s string) ([]Field, error) {
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	var fs []Field
	for k, v := range m {
		fs = append(fs, Field{Name: k, Spec: v})
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].Name < fs[j].Name })
	return fs, nil
}

// jsonSchema turns muninn's fields into the JSON schema Ollama's
// structured output takes, so enums are enforced while decoding.
func jsonSchema(fields []Field) map[string]any {
	props := map[string]any{}
	var req []string
	for _, f := range fields {
		switch {
		case f.Spec == "number":
			props[f.Name] = map[string]any{"type": "number"}
		case isEnum(f.Spec):
			props[f.Name] = map[string]any{"type": "string", "enum": strings.Split(f.Spec, "|")}
		default:
			props[f.Name] = map[string]any{"type": "string", "description": f.Spec}
		}
		req = append(req, f.Name)
	}
	return map[string]any{"type": "object", "properties": props, "required": req}
}

func isEnum(spec string) bool {
	return strings.Contains(spec, "|") && !strings.Contains(spec, " ")
}

func fieldsPrompt(fields []Field) string {
	var b strings.Builder
	b.WriteString("Reply with one JSON object with exactly these fields:\n")
	for _, f := range fields {
		switch {
		case f.Spec == "number":
			fmt.Fprintf(&b, "- %s: a number\n", f.Name)
		case isEnum(f.Spec):
			fmt.Fprintf(&b, "- %s: one of %s\n", f.Name, strings.ReplaceAll(f.Spec, "|", ", "))
		default:
			fmt.Fprintf(&b, "- %s: %s\n", f.Name, f.Spec)
		}
	}
	return b.String()
}

func (o *Ollama) item(ctx context.Context, model, goal string, fields []Field, path string) (map[string]string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	user := map[string]any{"role": "user"}
	switch ext {
	case ".txt":
		user["content"] = "Do the task for this one item.\n\n--- item ---\n" + string(data) + "\n--- end ---"
	default: // images
		user["content"] = "Do the task for this one image."
		user["images"] = []string{base64.StdEncoding.EncodeToString(data)}
	}
	msgs := []map[string]any{
		{"role": "system", "content": goal + "\n\n" + fieldsPrompt(fields)},
		user,
	}
	var problem string
	for try := 0; try < 2; try++ {
		reply, err := o.chat(ctx, model, msgs, jsonSchema(fields))
		if err != nil {
			return nil, err
		}
		vals, prob := checkReply(reply, fields)
		if prob == "" {
			return vals, nil
		}
		problem = prob
		msgs = append(msgs, map[string]any{"role": "assistant", "content": reply},
			map[string]any{"role": "user", "content": "That reply can't be used: " + prob + ". " + fieldsPrompt(fields)})
	}
	return nil, errors.New("reply did not fit the schema: " + problem)
}

// checkReply validates a reply against the fields. Problems name fields,
// never values, so they are safe to store.
func checkReply(reply string, fields []Field) (map[string]string, string) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(reply), &raw); err != nil {
		return nil, "not a JSON object"
	}
	out := map[string]string{}
	for _, f := range fields {
		v, ok := raw[f.Name]
		if !ok {
			return nil, "missing field " + f.Name
		}
		var s string
		switch x := v.(type) {
		case string:
			s = strings.TrimSpace(x)
		case float64:
			s = strconv.FormatFloat(x, 'f', -1, 64)
		case nil:
			s = ""
		default:
			b, _ := json.Marshal(x)
			s = string(b)
		}
		switch {
		case f.Spec == "number":
			if _, err := strconv.ParseFloat(s, 64); err != nil {
				return nil, f.Name + " is not a number"
			}
		case isEnum(f.Spec):
			okv := false
			for _, opt := range strings.Split(f.Spec, "|") {
				if s == opt {
					okv = true
				}
			}
			if !okv {
				return nil, f.Name + " is not one of the allowed values"
			}
		}
		out[f.Name] = s
	}
	return out, ""
}

func (o *Ollama) chat(ctx context.Context, model string, msgs []map[string]any, schema map[string]any) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": model, "messages": msgs, "stream": false, "format": schema,
		"options": map[string]any{"temperature": 0.2, "num_ctx": 16384},
	})
	req, _ := http.NewRequestWithContext(ctx, "POST", o.Host+"/api/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("ollama: HTTP %d", resp.StatusCode)
	}
	var r struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", err
	}
	return r.Message.Content, nil
}
