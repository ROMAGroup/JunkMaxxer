package lab

import (
	"context"
	"errors"
	"strings"
	"testing"

	"junkmaxxer/internal/agent"
	"junkmaxxer/internal/control"
	"junkmaxxer/internal/coord"
	"junkmaxxer/internal/store"
)

type planAgent struct{ prompt, answer string }

func (p *planAgent) Ask(_ context.Context, _, prompt string) (string, error) {
	p.prompt = prompt
	return p.answer, nil
}
func (p *planAgent) Describe() string { return "fake" }

func TestPlanSendsTheWholeContextAndFallsBackToTheRules(t *testing.T) {
	home := t.TempDir()
	tg := Target{Name: "app", Dir: t.TempDir()}
	prof := Profile{Target: "app", Inefficiencies: []Inefficiency{{Kind: "waiting", Summary: "s", Try: []string{"BUILT-IN"}}}}
	ctl := control.Control{Enabled: true, Agent: control.Agent{Enabled: true, Provider: control.ProviderCommand, MaxCallsPerDay: 5}}
	f := &planAgent{answer: `{"hypotheses":["FROM-MODEL\u001b[8m hidden", " "]}`}
	newAgent := func(control.Agent) (agent.Client, error) { return f, nil }
	about := func() (any, error) { return map[string]string{"history": "PAST-VERDICT"}, nil }

	titles := func() string {
		b, err := coord.Open(store.CoordDir(home))
		if err != nil {
			t.Fatal(err)
		}
		items, err := b.List()
		if err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		for _, it := range items {
			sb.WriteString(it.Title + "\n")
		}
		return sb.String()
	}
	ids, by, note, err := Plan(context.Background(), home, ctl, newAgent, tg, prof, about)
	if err != nil || by != "agent" || len(ids) != 1 || note != "" {
		t.Fatalf("%v %q %q %v", ids, by, note, err)
	}
	if !strings.Contains(f.prompt, "PAST-VERDICT") {
		t.Errorf("the model was not sent the context: %s", f.prompt)
	}
	if got := titles(); !strings.Contains(got, "FROM-MODEL") || strings.Contains(got, "\x1b") {
		t.Errorf("%q", got)
	}
	// No context, no model; and with the agent off the context is not even gathered.
	bad := func() (any, error) { return nil, errors.New("NO-CONTEXT") }
	if _, by, note, err = Plan(context.Background(), home, ctl, newAgent, tg, prof, bad); err != nil || by != "rules" || !strings.Contains(note, "NO-CONTEXT") {
		t.Errorf("%q %q %v", by, note, err)
	}
	ctl.Agent.Enabled = false
	if _, by, note, err = Plan(context.Background(), home, ctl, newAgent, tg, prof, bad); err != nil || by != "rules" || note != "" {
		t.Errorf("%q %q %v", by, note, err)
	}
	if !strings.Contains(titles(), "BUILT-IN") {
		t.Error("the built-in suggestion was not queued")
	}
}
