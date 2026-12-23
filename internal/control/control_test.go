package control

import (
	"os"
	"testing"
)

func TestDefaultIsEverythingOff(t *testing.T) {
	c, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled || c.Agent.Enabled || c.AutoApply || c.AgentMayRun() {
		t.Fatalf("a machine nobody configured must have everything off: %+v", c)
	}
}

func TestAgentNeedsBothSwitches(t *testing.T) {
	for _, tc := range []struct{ master, agent, want bool }{
		{false, false, false}, {false, true, false}, {true, false, false}, {true, true, true},
	} {
		c := Default()
		c.Enabled, c.Agent.Enabled = tc.master, tc.agent
		if got := c.AgentMayRun(); got != tc.want {
			t.Errorf("master=%v agent=%v: AgentMayRun=%v, want %v", tc.master, tc.agent, got, tc.want)
		}
	}
}

func TestSaveClampsAndRoundTrips(t *testing.T) {
	home := t.TempDir()
	c := Default()
	c.Enabled, c.IntervalSec, c.Agent.MaxCallsPerDay = true, 1, 100000
	if err := Save(home, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.IntervalSec != MinIntervalSec || got.Agent.MaxCallsPerDay != MaxCallsPerDay {
		t.Fatalf("%+v", got)
	}
}

func TestDamagedFileIsAnErrorNotOn(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(Path(home), []byte(`{"enabled": true, "bogus": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(home); err == nil {
		t.Fatal("unknown field must be refused")
	}
	for _, incomplete := range []string{`{"agent": {"provider": "command"}}`, `{"agent": {"provider": "http"}}`, `{"agent": {"provider": "http", "url": "ftp://x"}}`} {
		if err := os.WriteFile(Path(home), []byte(incomplete), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(home); err == nil {
			t.Fatalf("%s must be refused: the provider is missing what it needs", incomplete)
		}
	}
	if err := os.WriteFile(Path(home), []byte(`{"enabled": true, "agent": {"provider": "telepathy"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(home); err == nil {
		t.Fatal("unknown provider must be refused")
	}
}
