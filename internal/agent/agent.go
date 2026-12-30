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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/proc"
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

// DefaultExploreCommand lets the Claude Code CLI read the folder it is started in, and nothing
// else: only the three read-only file tools, no shell, no editing, no MCP servers. --restricted is
// what keeps those tools inside that folder: without it a codebase whose text talks the model
// into it could have files elsewhere on the machine read and repeated in the answer. (Checked
// against the real CLI: a read one folder up is refused.)
func DefaultExploreCommand(model string) []string {
	argv := []string{"claude", "-p", "--output-format", "json", "--tools", "Read,Grep,Glob", "--restricted", "--strict-mcp-config", "--no-session-persistence"}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	return argv
}

// Harness returns the command line for a known agent harness: how to give it one prompt and get
// one answer back, with its tools off where the harness has such a switch. All of them read the
// prompt from stdin: an argument has a length limit that an advice prompt exceeds, and cmd.exe,
// which runs the .cmd files npm installs on Windows, would read its text as commands.
// Only the claude entry has been run by this project; the rest follow each tool's documented
// non-interactive mode and may need adjusting with jm agent set -command.
func Harness(name, model string) (argv []string, ok bool) {
	withModel := func(argv []string, flag string) []string {
		if model != "" && flag != "" {
			return append(argv, flag, model)
		}
		return argv
	}
	switch name {
	case "claude":
		return DefaultCommand(model), true
	case "codex":
		return withModel([]string{"codex", "exec", "--skip-git-repo-check"}, "-m"), true // prompt on stdin
	case "gemini":
		return withModel([]string{"gemini"}, "-m"), true
	case "opencode":
		return withModel([]string{"opencode", "run"}, "-m"), true
	}
	return nil, false
}

// Harnesses lists the preset names.
func Harnesses() []string { return []string{"claude", "codex", "gemini", "opencode"} }

// Explorer is a client that can also be let loose, read-only, on a folder.
type Explorer interface {
	// CanExplore says whether an explore command is configured, so a caller can find out without
	// spending a call from the daily limit on the answer.
	CanExplore() bool
	Explore(ctx context.Context, dir, system, prompt string) (string, error)
}

// New builds the client for the configured provider. getenv is os.Getenv in production.
func New(a control.Agent, getenv func(string) string) (Client, error) {
	timeout := time.Duration(a.TimeoutSec) * time.Second
	switch a.Provider {
	case control.ProviderSubscription, control.ProviderCommand:
		argv := a.Command
		explore := a.ExploreCommand
		if len(argv) == 0 {
			argv = DefaultCommand(a.Model)
		}
		if len(explore) == 0 && argv[0] == "claude" {
			explore = DefaultExploreCommand(a.Model)
		}
		if _, err := exec.LookPath(argv[0]); err != nil {
			return nil, fmt.Errorf("agent command %q is not on PATH: install and sign in to it, or set another with jm agent set -command / -harness", argv[0])
		}
		return &cli{argv: argv, explore: explore, timeout: timeout}, nil
	case control.ProviderHTTP:
		key := ""
		if a.APIKeyEnv != "" {
			key = getenv(a.APIKeyEnv) // optional: a local server needs none
		}
		return &chat{url: strings.TrimRight(a.URL, "/") + "/chat/completions", key: key, model: a.Model, http: &http.Client{Timeout: timeout}}, nil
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
	explore []string
	timeout time.Duration
}

// exploreTimeout is the least time an agent gets that reads files before it answers: that is many
// model turns, and the configured limit is meant for one.
const exploreTimeout = 10 * time.Minute

func (c *cli) Describe() string { return "the " + c.argv[0] + " command" }

// maxArgPrompt is the longest prompt passed as a command-line argument. Systems cap the length
// of a command line (some at 8191 characters), so longer prompts need a harness that reads stdin.
const maxArgPrompt = 6000

// place puts the prompt where the command wants it: in place of a {prompt} argument, or on stdin.
func place(argv []string, prompt string) (out []string, stdin string, err error) {
	out = make([]string, len(argv))
	used := false
	for i, a := range argv {
		if strings.Contains(a, "{prompt}") {
			a, used = strings.ReplaceAll(a, "{prompt}", prompt), true
		}
		out[i] = a
	}
	if !used {
		return out, prompt, nil
	}
	if len(prompt) > maxArgPrompt {
		return nil, "", fmt.Errorf("%w: the prompt is %d characters, too long to pass to %s as an argument; use a command that reads the prompt from stdin (no {prompt} in it)", errNotSent, len(prompt), argv[0])
	}
	return out, "", nil
}

func (c *cli) CanExplore() bool { return len(c.explore) > 0 }

// Explore runs the harness inside dir with its read-only file tools on. It is only ever called
// by an explicit operator command, never by the background service.
func (c *cli) Explore(ctx context.Context, dir, system, prompt string) (string, error) {
	if len(c.explore) == 0 {
		return "", errors.New("this agent has no read-only explore command configured (jm agent set -explore-command \"...\")")
	}
	return c.run(ctx, c.explore, dir, max(c.timeout, exploreTimeout), system, prompt)
}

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
	// An empty folder of its own: the CLI finds no project files, instructions or settings there.
	dir, err := os.MkdirTemp("", "jm-agent-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	return c.run(ctx, c.argv, dir, c.timeout, system, prompt)
}

func (c *cli) run(ctx context.Context, argv []string, dir string, timeout time.Duration, system, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv, stdin, err := place(argv, system+"\n\n"+prompt)
	if err != nil {
		return "", err
	}
	cmd := proc.Command(ctx, argv...)
	if ext := strings.ToLower(filepath.Ext(cmd.Path)); stdin == "" && (ext == ".cmd" || ext == ".bat") {
		return "", fmt.Errorf("%w: %s is a batch file, and cmd.exe would read the prompt's text as commands: use a command that reads the prompt from stdin (no {prompt} in it)", errNotSent, c.argv[0])
	}
	cmd.Dir = dir
	cmd.Env = scrubbed(os.Environ())
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &capped{w: &stdout, left: 1 << 20}, &capped{w: &stderr, left: 64 << 10}
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s did not answer within %s (jm agent set -timeout SEC allows up to 900)", argv[0], timeout)
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		// A CLI that prints an envelope says in it what went wrong: a limit reached, not signed in.
		if _, said := unwrapCLI(stdout.Bytes()); errors.Is(said, errReported) {
			return "", said
		}
		return "", fmt.Errorf("%s failed: %w: %s", argv[0], err, firstLine(stderr.String(), stdout.String()))
	}
	return unwrapCLI(stdout.Bytes())
}

// errNotSent marks a prompt that never left: nothing was asked, so nothing counts against the limit.
var errNotSent = errors.New("not sent")

var errReported = errors.New("the agent command reported an error")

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
		return "", fmt.Errorf("%w: %s", errReported, firstLine(*env.Result))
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
		"max_tokens": 32000, // the model's thinking counts towards it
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
		msg := fmt.Errorf("API returned %d %s: %s", resp.StatusCode, e.Error.Type, without(e.Error.Message, a.key))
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

// --- http provider: an OpenAI-compatible chat-completions endpoint ---

type chat struct {
	url, key, model string
	http            *http.Client
}

func (c *chat) Describe() string { return "http endpoint " + ShowURL(c.url) + ", model " + c.model }

var reUserInfo = regexp.MustCompile(`//[^/?#]*@`)

// ShowURL is an endpoint's address without a name, password or query, which may hold a credential.
func ShowURL(s string) string {
	s, _, _ = strings.Cut(s, "?")
	return reUserInfo.ReplaceAllString(s, "//")
}

// without removes a key from text: servers repeat the key they refused, and errors are stored.
func without(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[key]")
}

func (c *chat) Ask(ctx context.Context, system, prompt string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model": c.model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": prompt},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error // its text repeats the address
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("could not reach %s: %w", ShowURL(c.url), err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s returned %d: %s", ShowURL(c.url), resp.StatusCode, firstLine(without(string(raw), c.key)))
	}
	var m struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || len(m.Choices) == 0 {
		return "", errors.New("the endpoint's answer is not a chat completion (is the URL the base address ending in /v1?)")
	}
	if m.Choices[0].FinishReason == "length" {
		return "", errors.New("the answer was cut off at the model's output limit")
	}
	if strings.TrimSpace(m.Choices[0].Message.Content) == "" {
		return "", errors.New("the endpoint answered with no text")
	}
	return m.Choices[0].Message.Content, nil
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

// Plain replaces what a terminal would act on, or what hides text, by spaces. A model's words and a
// server's errors are other people's text, and they are printed.
func Plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return ' '
		}
		return r
	}, s)
}

func firstLine(ss ...string) string {
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			line, _, _ := strings.Cut(Plain(s), "\n")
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

// AskInBackground is Ask for the service. It leaves half of the day's calls (rounded down) to the
// person at the machine: a finding that stays open is asked about every few hours, which otherwise
// uses up the whole limit before anyone runs jm advise.
func AskInBackground(ctx context.Context, home string, a control.Agent, c Client, purpose, system, prompt string) (string, error) {
	kept := a.MaxCallsPerDay / 2
	used, err := Recent(home, time.Now())
	if err != nil {
		return "", err
	}
	if used >= a.MaxCallsPerDay-kept {
		return "", fmt.Errorf("%w for the background service (%d used; %d of %d are kept for commands you run)", ErrBudget, used, kept, a.MaxCallsPerDay)
	}
	return Ask(ctx, home, a, c, purpose, system, prompt)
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
		return "", fmt.Errorf("%w (%d of %d; jm agent set -max-calls N allows more)", ErrBudget, used, a.MaxCallsPerDay)
	}
	text, askErr := c.Ask(ctx, system, prompt)
	if errors.Is(askErr, errNotSent) {
		return "", askErr
	}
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
