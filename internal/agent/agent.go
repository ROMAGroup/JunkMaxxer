// Package agent asks a model one question and returns its text. It is the only place JunkMaxxer
// talks to a model, and it gives the model no tools: the answer is data that the caller validates
// (see internal/evolve), never a command that runs.
//
// Two providers:
//
//   - subscription: runs an agent command line that is already signed in on this machine (by
//     default the Claude Code CLI in print mode, tools off). Usage goes to that sign-in's plan.
//     API-key variables are removed from the child's environment so the plan is what is used.
//   - api: POSTs to the Claude Messages API with a key read from an environment variable. The
//     request is written with net/http rather than the official SDK because this module is locked
//     to zero dependencies (internal/directive tests go.mod); the request shape follows the
//     published raw-HTTP reference.
//
// Every call is counted in JM_HOME/agent/calls.jsonl and refused past the daily limit.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"junkmaxxer/internal/control"
)

// Client answers one prompt.
type Client interface {
	Ask(ctx context.Context, system, prompt string) (string, error)
	Describe() string
}

// ErrBudget means the daily call limit is used up.
var ErrBudget = errors.New("agent call limit for the last 24 hours is used up")

// DefaultCommand is the subscription provider's command when none is configured: the Claude Code
// CLI, print mode, JSON envelope, every built-in tool off, no MCP servers, nothing saved.
func DefaultCommand(model string) []string {
	argv := []string{"claude", "-p", "--output-format", "json", "--tools", "", "--strict-mcp-config", "--no-session-persistence"}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	return argv
}

// New builds the client for the configured provider. getenv is os.Getenv in production.
func New(a control.Agent, getenv func(string) string) (Client, error) {
	timeout := time.Duration(a.TimeoutSec) * time.Second
	switch a.Provider {
	case control.ProviderSubscription:
		argv := a.Command
		if len(argv) == 0 {
			argv = DefaultCommand(a.Model)
		}
		if _, err := exec.LookPath(argv[0]); err != nil {
			return nil, fmt.Errorf("subscription agent command %q is not on PATH: install and sign in to it, or set another command with jm agent set -command", argv[0])
		}
		return &cli{argv: argv, timeout: timeout}, nil
	case control.ProviderAPI:
		key := getenv(a.APIKeyEnv)
		if key == "" {
			return nil, fmt.Errorf("api provider: environment variable %s is empty in the service's environment; set it for the account the service runs as, or use the subscription provider", a.APIKeyEnv)
		}
		return &api{key: key, model: a.Model, url: "https://api.anthropic.com/v1/messages",
			http: &http.Client{Timeout: timeout}}, nil
	}
	return nil, fmt.Errorf("unknown agent provider %q", a.Provider)
}

// --- subscription provider ---

type cli struct {
	argv    []string
	timeout time.Duration
}

func (c *cli) Describe() string { return "subscription via " + c.argv[0] }

// scrubbed returns the environment without variables that would switch a signed-in CLI over to
// API-key billing, or make it think it is nested inside another agent session.
func scrubbed(environ []string) []string {
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(name)
		if up == "ANTHROPIC_API_KEY" || up == "ANTHROPIC_AUTH_TOKEN" || up == "CLAUDECODE" ||
			strings.HasPrefix(up, "CLAUDE_CODE_") || strings.HasPrefix(up, "JM_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (c *cli) Ask(ctx context.Context, system, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	// An empty folder of its own: the CLI finds no project files, instructions or settings there.
	dir, err := os.MkdirTemp("", "jm-agent-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, c.argv[0], c.argv[1:]...)
	cmd.Dir = dir
	cmd.Env = scrubbed(os.Environ())
	cmd.Stdin = strings.NewReader(system + "\n\n" + prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &capped{w: &stdout, left: 1 << 20}, &capped{w: &stderr, left: 64 << 10}
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s did not answer within %s", c.argv[0], c.timeout)
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("%s failed: %w: %s", c.argv[0], err, firstLine(stderr.String(), stdout.String()))
	}
	return unwrapCLI(stdout.Bytes())
}

// unwrapCLI reads the Claude Code JSON envelope ({"result": "...", "is_error": false}). Output
// that is not that envelope is returned as it is, so other agent CLIs work too.
func unwrapCLI(out []byte) (string, error) {
	var env struct {
		Result  *string `json:"result"`
		IsError bool    `json:"is_error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &env); err != nil || env.Result == nil {
		s := strings.TrimSpace(string(out))
		if s == "" {
			return "", errors.New("the agent command printed nothing")
		}
		return s, nil
	}
	if env.IsError {
		return "", fmt.Errorf("the agent command reported an error: %s", firstLine(*env.Result))
	}
	return *env.Result, nil
}

// --- api provider ---

type api struct {
	key, model, url string
	http            *http.Client
}

func (a *api) Describe() string { return "api key, model " + a.model }

func (a *api) Ask(ctx context.Context, system, prompt string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model":      a.model,
		"max_tokens": 16000,
		"system":     system,
		// A refused request is re-served by a fallback model inside the same call.
		"fallbacks": "default",
		"messages":  []map[string]string{{"role": "user", "content": prompt}},
	})
	if err != nil {
		return "", err
	}
	var last error
	for attempt := range 2 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
		text, retry, err := a.once(ctx, body)
		if err == nil {
			return text, nil
		}
		last = err
		if !retry {
			break
		}
	}
	return "", last
}

func (a *api) once(ctx context.Context, body []byte) (text string, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", a.key)
	req.Header.Set("anthropic-version", "2026-10-21")
	req.Header.Set("anthropic-beta", "server-side-fallback-2026-07-01")
	resp, err := a.http.Do(req)
	if err != nil {
		return "", true, fmt.Errorf("could not reach the API: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", true, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := fmt.Errorf("API returned %d %s: %s", resp.StatusCode, e.Error.Type, e.Error.Message)
		switch {
		case resp.StatusCode == 401 || resp.StatusCode == 403:
			return "", false, fmt.Errorf("%w (check the key in the configured environment variable)", msg)
		case resp.StatusCode == 429 || resp.StatusCode >= 500:
			return "", true, msg
		}
		return "", false, msg
	}
	var m struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", false, fmt.Errorf("unreadable API response: %w", err)
	}
	switch m.StopReason {
	case "refusal":
		return "", false, errors.New("the model declined the request")
	case "max_tokens":
		return "", false, errors.New("the answer was cut off at the token limit")
	}
	var sb strings.Builder
	for _, c := range m.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	if sb.Len() == 0 {
		return "", false, errors.New("the API answered with no text")
	}
	return sb.String(), false, nil
}

// --- shared ---

type capped struct {
	w    io.Writer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	if n := min(len(p), c.left); n > 0 {
		c.w.Write(p[:n])
		c.left -= n
	}
	return len(p), nil
}

func firstLine(ss ...string) string {
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			line, _, _ := strings.Cut(s, "\n")
			return line[:min(len(line), 300)]
		}
	}
	return "(no output)"
}

// ExtractJSON returns the first complete JSON object in s. Models often wrap an answer in a
// sentence or a code fence; only the object is taken, and it is validated again by the caller.
func ExtractJSON(s string) ([]byte, error) {
	for start := strings.IndexByte(s, '{'); start >= 0; {
		dec := json.NewDecoder(strings.NewReader(s[start:]))
		var raw json.RawMessage
		if err := dec.Decode(&raw); err == nil {
			return raw, nil
		}
		next := strings.IndexByte(s[start+1:], '{')
		if next < 0 {
			break
		}
		start += 1 + next
	}
	return nil, errors.New("no JSON object in the answer")
}

// Call is one line of the call ledger.
type Call struct {
	Time     time.Time `json:"time"`
	Provider string    `json:"provider"`
	Purpose  string    `json:"purpose"`
	OK       bool      `json:"ok"`
	Ms       int64     `json:"ms"`
	Error    string    `json:"error,omitempty"`
}

func ledgerPath(home string) string { return filepath.Join(home, "agent", "calls.jsonl") }

// Recent counts the calls made in the 24 hours before now.
func Recent(home string, now time.Time) (int64, error) {
	f, err := os.Open(ledgerPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var n int64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var c Call
		if json.Unmarshal(sc.Bytes(), &c) == nil && now.Sub(c.Time) < 24*time.Hour {
			n++
		}
	}
	return n, sc.Err()
}

// Ask checks the daily limit, makes the call, and records it whether it worked or not (a failed
// call still counts: a provider that keeps failing must not be retried without limit).
func Ask(ctx context.Context, home string, a control.Agent, c Client, purpose, system, prompt string) (string, error) {
	now := time.Now()
	used, err := Recent(home, now)
	if err != nil {
		return "", err
	}
	if used >= a.MaxCallsPerDay {
		return "", fmt.Errorf("%w (%d of %d)", ErrBudget, used, a.MaxCallsPerDay)
	}
	text, askErr := c.Ask(ctx, system, prompt)
	rec := Call{Time: now.UTC(), Provider: a.Provider, Purpose: purpose, OK: askErr == nil, Ms: time.Since(now).Milliseconds()}
	if askErr != nil {
		rec.Error = askErr.Error()
	}
	if err := appendLine(ledgerPath(home), rec); err != nil {
		return "", err
	}
	return text, askErr
}

func appendLine(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}
