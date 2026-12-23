// Package control holds JunkMaxxer's two switches and the settings of the background service.
//
// There is one master switch (JunkMaxxer on/off) and one agent switch. The agent runs only when
// both are on (rules.AgentMayRun). Both default to off: nothing runs in the background, and no
// model is called, until the operator turns it on. The file lives in JM_HOME as control.json and
// is replaced atomically, so the running service always reads a whole file.
package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
)

const File = "control.json"

// Agent provider kinds.
const (
	// ProviderSubscription runs an agent command line (by default the Claude Code CLI) that is
	// already signed in on this machine, so usage is charged to that sign-in's plan, not to an
	// API key.
	ProviderSubscription = "subscription"
	// ProviderAPI calls the Claude Messages API with a key read from an environment variable.
	ProviderAPI = "api"
	// ProviderCommand runs any other agent harness or model CLI (Command is required). The
	// prompt goes to its stdin, or replaces a {prompt} argument if the command has one.
	ProviderCommand = "command"
	// ProviderHTTP posts to a chat-completions endpoint of the widely used OpenAI-compatible
	// shape (URL is required): local model servers and most gateways speak it.
	ProviderHTTP = "http"
)

// Bounds for settings. The service clamps to these, so no edit (by a person or by the agent) can
// make the watcher a load of its own or switch its checks off by stretching the interval.
const (
	MinIntervalSec, MaxIntervalSec = 60, 3600
	MinCallsPerDay, MaxCallsPerDay = 0, 48
	DefaultIntervalSec             = 300
	DefaultCallsPerDay             = 4
	DefaultAPIKeyEnv               = "ANTHROPIC_API_KEY"
	DefaultModel                   = "claude-opus-5-5"
)

// Agent is the agent's own switch and how to reach a model.
type Agent struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"` // subscription | api
	// Command is the subscription provider's command line. Empty means the built-in default (the
	// Claude Code CLI in print mode with its tools off). The prompt is written to its stdin.
	Command []string `json:"command,omitempty"`
	Model   string   `json:"model,omitempty"`
	// APIKeyEnv names the environment variable holding the key for the api provider. The key
	// itself is never written to disk by JunkMaxxer.
	APIKeyEnv      string `json:"api_key_env,omitempty"`
	MaxCallsPerDay int64  `json:"max_calls_per_day"`
	TimeoutSec     int64  `json:"timeout_sec,omitempty"`
	// URL is the http provider's base address, for example http://localhost:11434/v1.
	URL string `json:"url,omitempty"`
	// Harness records which preset Command came from (claude, codex, gemini, opencode), if any.
	Harness string `json:"harness,omitempty"`
	// ExploreCommand, when set, is a command line that lets the harness READ a codebase it is
	// started in (jm advise -explore). It must not be able to change files. Empty means the
	// built-in read-only form for the Claude Code CLI, when that is the harness in use.
	ExploreCommand []string `json:"explore_command,omitempty"`
}

// Canary is the operator's benchmark: a command whose wall time decides whether a change that
// affects running work is kept. Without one, such changes are only proposed, never applied.
type Canary struct {
	Argv []string `json:"argv,omitempty"`
	Dir  string   `json:"dir,omitempty"`
	Runs int      `json:"runs,omitempty"`
}

type Control struct {
	Enabled     bool   `json:"enabled"`      // the master switch
	IntervalSec int64  `json:"interval_sec"` // seconds between watch cycles
	Agent       Agent  `json:"agent"`
	Canary      Canary `json:"canary,omitempty"`
	// AutoApply lets the service apply reversible setting changes on its own. Off: it records
	// proposals for the operator (jm evolve list / apply).
	AutoApply bool `json:"auto_apply"`
}

// Default is what a machine has before anyone ran jm on: everything off.
func Default() Control {
	return Control{
		IntervalSec: DefaultIntervalSec,
		Agent: Agent{Provider: ProviderSubscription, Model: DefaultModel, APIKeyEnv: DefaultAPIKeyEnv,
			MaxCallsPerDay: DefaultCallsPerDay, TimeoutSec: 180},
	}
}

func Path(home string) string { return filepath.Join(home, File) }

// Load reads control.json. A missing file is the default (all off), not an error. A damaged file
// is an error: the service treats that as "off" rather than guessing what was meant.
func Load(home string) (Control, error) {
	b, err := os.ReadFile(Path(home))
	if errors.Is(err, fs.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Control{}, err
	}
	c := Default()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Control{}, fmt.Errorf("parse %s: %w", Path(home), err)
	}
	return c.normalize()
}

func (c Control) normalize() (Control, error) {
	c.IntervalSec = rules.Clamp(c.IntervalSec, MinIntervalSec, MaxIntervalSec)
	c.Agent.MaxCallsPerDay = rules.Clamp(c.Agent.MaxCallsPerDay, MinCallsPerDay, MaxCallsPerDay)
	c.Agent.TimeoutSec = rules.Clamp(c.Agent.TimeoutSec, 10, 900)
	switch c.Agent.Provider {
	case ProviderSubscription, ProviderAPI:
	case ProviderCommand:
		if len(c.Agent.Command) == 0 {
			return c, errors.New("agent provider \"command\" needs a command line (jm agent set -command \"...\" or -harness NAME)")
		}
	case ProviderHTTP:
		if !strings.HasPrefix(c.Agent.URL, "http://") && !strings.HasPrefix(c.Agent.URL, "https://") {
			return c, errors.New("agent provider \"http\" needs -url, the base address of a chat-completions endpoint (for example http://localhost:11434/v1)")
		}
	case "":
		c.Agent.Provider = ProviderSubscription
	default:
		return c, fmt.Errorf("agent provider %q: want %q, %q, %q or %q", c.Agent.Provider, ProviderSubscription, ProviderAPI, ProviderCommand, ProviderHTTP)
	}
	if c.Agent.APIKeyEnv == "" {
		c.Agent.APIKeyEnv = DefaultAPIKeyEnv
	}
	if c.Agent.Model == "" {
		c.Agent.Model = DefaultModel
	}
	// Five runs a side is the fewest at which a real speed-up can be told from chance at the 5%
	// level (see internal/stats), so the canary never does fewer.
	c.Canary.Runs = int(rules.Clamp(int64(c.Canary.Runs), 5, 12))
	return c, nil
}

// Save validates and writes the control file.
func Save(home string, c Control) error {
	c, err := c.normalize()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(Path(home), append(b, '\n'), 0o600)
}

// AgentMayRun applies the switch rule to this control state.
func (c Control) AgentMayRun() bool { return rules.AgentMayRun(c.Enabled, c.Agent.Enabled) }

// Throttle is a temporary cap on governed job counts, set by the service when it measures the
// machine running slow. It expires by itself.
type Throttle struct {
	JobsPct int       `json:"jobs_pct"`
	Until   time.Time `json:"until"`
	Why     string    `json:"why"`
}

func throttlePath(home string) string { return filepath.Join(home, "daemon", "throttle.json") }

// SetThrottle writes the cap. pct outside 1..99 or an Until in the past clears it.
func SetThrottle(home string, t Throttle, now time.Time) error {
	if t.JobsPct < 1 || t.JobsPct > 99 || !t.Until.After(now) {
		err := os.Remove(throttlePath(home))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(throttlePath(home)), 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(throttlePath(home), append(b, '\n'), 0o600)
}

// ActiveThrottle returns the cap in force at now. There is none when the file is missing,
// damaged or expired, or when JunkMaxxer is switched off.
func ActiveThrottle(home string, now time.Time) (Throttle, bool) {
	c, err := Load(home)
	if err != nil || !c.Enabled {
		return Throttle{}, false
	}
	b, err := os.ReadFile(throttlePath(home))
	if err != nil {
		return Throttle{}, false
	}
	var t Throttle
	if json.Unmarshal(b, &t) != nil || t.JobsPct < 1 || t.JobsPct > 99 || !t.Until.After(now) {
		return Throttle{}, false
	}
	return t, true
}
