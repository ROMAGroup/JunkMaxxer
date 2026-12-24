package evolve

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/watch"
)

type seen struct{ prompt string }

func (p *seen) Ask(_ context.Context, _, s string) (string, error) {
	p.prompt = s
	return `{"proposals":[]}`, nil
}
func (p *seen) Describe() string { return "seen" }

func TestNoFormOfTheUsersFolderIsSent(t *testing.T) {
	user := filepath.Join(t.TempDir(), "TOM&JERRY") // JSON writes the & as an escape
	t.Setenv("USERPROFILE", user)
	t.Setenv("HOME", user)
	home := filepath.Join(user, "jm")
	open := "open " + filepath.Join(home, "policy.json")
	for name, detail := range map[string]string{
		"escaped": open,
		"cut":     strings.Repeat("x", 200-len(open)+len("policy.json")+6) + open, // ends inside the name
	} {
		p := &seen{}
		j := []Entry{{Status: Failed, Detail: detail, Proposal: Proposal{Finding: "k"}}}
		if _, _, err := AgentPlan(context.Background(), home, p, []watch.Finding{{Kind: "k"}}, State{Control: control.Default(), Now: time.Now()}, nil, j); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(p.prompt, "TOM") || !strings.Contains(p.prompt, "earlier_corrections") {
			t.Errorf("%s: %s", name, p.prompt)
		}
	}
}
