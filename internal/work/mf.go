package work

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// MF is the part of the MachineFriends client contract (1.x) muninn uses.
type MF interface {
	Capabilities(ctx context.Context) (*Caps, error)
	Submit(ctx context.Context, req SubmitRequest) (string, error)
	Show(ctx context.Context, id string) (*Task, error)
}

type Caps struct {
	ContractVersion string `json:"contract_version"`
	Worker          struct {
		Installed bool `json:"installed"`
		Running   bool `json:"running"`
	} `json:"worker"`
	TaskKinds []string   `json:"task_kinds"`
	Models    []ModelCap `json:"models"`
	Limits    struct {
		MaxItemChars int `json:"max_item_chars"`
	} `json:"limits"`
	Privacy struct {
		LocalOnlyEnforced bool `json:"local_only_enforced"`
	} `json:"privacy"`
}

type ModelCap struct {
	Name       string `json:"name"`
	Model      string `json:"model"`
	Strength   int    `json:"strength"`
	Local      bool   `json:"local"`
	Vision     bool   `json:"vision"`
	VisionOnly bool   `json:"vision_only"`
}

type SubmitRequest struct {
	Project, InputDir, Schema, Rigor, Model, Title, Goal string
	Priority                                             int
}

type Task struct {
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Verdict    string   `json:"verdict"`
	Confidence *float64 `json:"confidence"`
	Artifacts  []string `json:"artifacts"`
	// Attempts is outside the client contract ("others may appear"); trials
	// use it for timings when present and do without it otherwise.
	Attempts []Attempt `json:"attempts,omitempty"`
}

type Attempt struct {
	Model   string    `json:"model"`
	Role    string    `json:"role"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	OutTok  int       `json:"out_tokens"`
}

func (t *Task) Terminal() bool {
	switch t.State {
	case "done", "review", "failed", "blocked", "cancelled", "split":
		return true
	}
	return false
}

// CLI talks to the machinefriends binary. Its stdout can carry task results,
// which may quote archive content, so it is parsed here and never printed.
type CLI struct{ Bin string }

func NewCLI() *CLI {
	bin := os.Getenv("MF_BIN")
	if bin == "" {
		if p, err := exec.LookPath("machinefriends"); err == nil {
			bin = p
		} else {
			bin = "machinefriends"
		}
	}
	return &CLI{Bin: bin}
}

func (c *CLI) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		// stderr carries MachineFriends' own messages, not task content.
		return nil, fmt.Errorf("machinefriends %s: %v: %s", args[0], err, strings.TrimSpace(lastLine(errb.String())))
	}
	return out.Bytes(), nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

func (c *CLI) Capabilities(ctx context.Context) (*Caps, error) {
	out, err := c.run(ctx, "capabilities", "--json")
	if err != nil {
		return nil, err
	}
	var caps Caps
	if err := json.Unmarshal(out, &caps); err != nil {
		return nil, fmt.Errorf("capabilities: %w", err)
	}
	return &caps, nil
}

func (c *CLI) Submit(ctx context.Context, r SubmitRequest) (string, error) {
	args := []string{"submit", "--json", "--local-only", "--kind", "data",
		"--project", r.Project, "--input", r.InputDir, "--schema", r.Schema,
		"--rigor", r.Rigor, "--title", r.Title, "--priority", fmt.Sprint(r.Priority)}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	args = append(args, r.Goal)
	out, err := c.run(ctx, args...)
	if err != nil {
		return "", err
	}
	var t Task
	if err := json.Unmarshal(out, &t); err != nil || t.ID == "" {
		return "", errors.New("submit: no task id in reply")
	}
	return t.ID, nil
}

func (c *CLI) Show(ctx context.Context, id string) (*Task, error) {
	out, err := c.run(ctx, "show", id, "--json")
	if err != nil {
		return nil, err
	}
	var t Task
	if err := json.Unmarshal(out, &t); err != nil {
		return nil, fmt.Errorf("show: %w", err)
	}
	return &t, nil
}

// CheckCaps refuses to hand private data to a MachineFriends that can't
// promise to keep it local.
func CheckCaps(c *Caps) error {
	if !strings.HasPrefix(c.ContractVersion, "1.") {
		return fmt.Errorf("machinefriends contract %q is not 1.x", c.ContractVersion)
	}
	if !c.Privacy.LocalOnlyEnforced {
		return errors.New("machinefriends does not enforce local-only work; refusing to send archive data")
	}
	hasData := false
	for _, k := range c.TaskKinds {
		if k == "data_per_item" {
			hasData = true
		}
	}
	if !hasData {
		return errors.New("machinefriends offers no per-item data tasks")
	}
	return nil
}

// PickModel chooses the local model a recipe's work is pinned to. An
// override (config name) wins if it qualifies. Cloud models are never picked.
func PickModel(c *Caps, r Recipe, override string) (ModelCap, error) {
	var cands []ModelCap
	for _, m := range Eligible(c, r) {
		if override != "" && m.Name == override {
			return m, nil
		}
		cands = append(cands, m)
	}
	if len(cands) == 0 {
		return ModelCap{}, fmt.Errorf("no local model can do %s (needs %s, strength %d)", r.Name, r.Needs, r.MinStrength)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.Strength != b.Strength {
			if r.PreferStrong {
				return a.Strength > b.Strength
			}
			return a.Strength < b.Strength
		}
		// For text work, a dedicated text model before a multimodal one.
		// A guess: muninn work trial measures it instead.
		if r.Needs == NeedsText && a.Vision != b.Vision {
			return !a.Vision
		}
		return a.Name < b.Name
	})
	return cands[0], nil
}

// Eligible lists the local models that can do a recipe's work.
func Eligible(c *Caps, r Recipe) []ModelCap {
	var out []ModelCap
	for _, m := range c.Models {
		if !m.Local || m.Strength < r.MinStrength {
			continue
		}
		if r.Needs == NeedsVision && !m.Vision {
			continue
		}
		if r.Needs == NeedsText && m.VisionOnly {
			continue
		}
		out = append(out, m)
	}
	return out
}
