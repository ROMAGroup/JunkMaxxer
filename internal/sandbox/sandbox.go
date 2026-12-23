// Package sandbox decides where a judged command runs.
//
// JunkMaxxer's judges (`jm check`, `jm lab try`) execute code that the party being judged wrote:
// its tests, its build, its program. Run directly, that code has the judge's whole access to the
// machine, the signing key in JM_HOME included. This package is the one place that turns "run
// this argv in this folder" into the argv that is really executed, in one of two modes:
//
//   - none (the default): the argv is returned unchanged and runs as the judge, with the judge's
//     environment and file access. This is exactly the behaviour before this package existed. It
//     protects nothing.
//   - container: the argv is wrapped in `ENGINE run --rm ...` (docker or podman, found on PATH).
//     The container sees only the folders the caller lists, each at a fixed path (/jm/m0,
//     /jm/m1, ...), read-only unless asked otherwise; it gets no network unless the operator
//     switched it on; it gets none of the judge's environment; and it is capped at the policy's
//     job RAM. JM_HOME is never mounted, and a mount that overlaps it is refused.
//
// What container mode does not give, stated once here and repeated in JUDGE.md:
//
//   - It is a container, not a virtual machine: one kernel, the engine's default capabilities,
//     the image's default user. A kernel or engine escape is outside what this defends against.
//   - Anyone who may talk to the container engine can mount any folder into a container of their
//     own. It keeps contained code away from JM_HOME; it does not keep a host user who can run
//     `docker` away from it.
//   - The judged workload must run in the image. A Linux image does not run a program built for
//     Windows or macOS, and the image must already hold the tools the command needs (nothing is
//     pulled or installed: `--pull=never`).
//   - Every command pays a container start. A timing made through it includes that start.
//   - Whatever the engine prints on stderr (warnings) becomes part of the command's output.
//   - A mount is checked against JM_HOME and then handed to the engine by path. Someone who can
//     replace that folder with a link between the check and the engine's mount can redirect it.
//     Only a user of the host itself can do that, and such a user is already outside the box.
//
// Detection follows internal/cache and internal/autostart: an engine is used when it is found on
// PATH, through an injectable LookPath. There is no operating-system switch. Windows drive-letter
// paths are handled as text, so the same code builds the command on every host.
//
// Container mode was written on a machine with no container engine. Its command construction is
// tested everywhere; the commands themselves run only in CI (Linux, docker).
package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/store"
)

// File is the name of the settings file in JM_HOME.
const File = "sandbox.json"

// Modes.
const (
	ModeNone      = "none"
	ModeContainer = "container"
)

// Fixed places inside a container. Host paths never appear in it.
const (
	mountRoot  = "/jm/m" // + the mount's index
	spoolMount = "/jm/spool"

	// FirstMount is where the first folder in Spec.Mounts appears.
	FirstMount = mountRoot + "0"
)

// spoolFolders are the two folders of a spool (internal/judge): what clients write, and what
// the judge writes.
var spoolFolders = [2]string{"requests", "results"}

// SpoolEnv and PathMapEnv are what a boxed program is told: where the spool is, and which host
// folder each of its mounts is (as a JSON object, container path -> host path), so that a
// request it writes for the judge can name host paths.
const (
	SpoolEnv   = "JM_SPOOL"
	PathMapEnv = "JM_PATH_MAP"
)

// Config is sandbox.json.
type Config struct {
	Mode string `json:"mode"`
	// Engine is the container program. Empty means: docker if it is on PATH, else podman.
	Engine string `json:"engine,omitempty"`
	// Image has no default. Nothing is pulled for the operator: an image is something they chose
	// and fetched.
	Image string `json:"image,omitempty"`
	// Network gives judged code network access. Off by default.
	Network bool `json:"network,omitempty"`
	// MemoryMB caps the container's RAM (and forbids it swap). 0 means the policy's job RAM, so
	// that a container is held to the same budget as every other job; with no policy either,
	// there is no cap, because JunkMaxxer does not guess a machine's memory.
	MemoryMB int64 `json:"memory_mb,omitempty"`
	// CPUs caps the container's CPU share (the engine's --cpus; fractions allowed). 0 = no cap.
	CPUs float64 `json:"cpus,omitempty"`
	// User is passed as the engine's --user (for example "1000:1000"). Empty leaves the image's
	// default. It matters on Linux with a root-run engine, where a container's root writes files
	// into a writable mount as the host's root.
	User string `json:"user,omitempty"`
	// Spool is the judge's request/result folder (internal/judge). Empty means a sibling of
	// JM_HOME. It is stored here so that one file describes the whole isolation setup.
	Spool string `json:"spool,omitempty"`
	// WarmedFrom is the image the current one was built from by `jm judge warm`; empty if the
	// image was set by hand.
	WarmedFrom string `json:"warmed_from,omitempty"`
}

var (
	imageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./@:+-]*$`)
	userRe  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(:[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`)
	envRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

const maxMemoryMB = 1 << 24 // the same bound as the policy's budgets

// Validate checks a Config and fills in the default mode.
func (c Config) Validate() (Config, error) {
	if c.Mode == "" {
		c.Mode = ModeNone
	}
	if c.Mode != ModeNone && c.Mode != ModeContainer {
		return c, fmt.Errorf("mode %q is not known: use %s or %s", c.Mode, ModeNone, ModeContainer)
	}
	// Engine and image become words on a command line. A value that starts with '-' would be
	// read by the engine as one of its own options (--privileged, say), so it is refused.
	// (An engine may be a full path, which on some systems has spaces in it.)
	if strings.HasPrefix(c.Engine, "-") || strings.ContainsAny(c.Engine, "\x00\r\n") {
		return c, fmt.Errorf("engine %q is not a program name", c.Engine)
	}
	if c.Image != "" && !imageRe.MatchString(c.Image) {
		return c, fmt.Errorf("image %q is not an image name", c.Image)
	}
	if c.Mode == ModeContainer && c.Image == "" {
		return c, errors.New("container mode needs an image, and none is set. Choose one that can build and run what is judged, fetch it yourself (for example: docker pull golang:1.24), then: jm judge set -image NAME")
	}
	if c.MemoryMB < 0 || c.MemoryMB > maxMemoryMB {
		return c, fmt.Errorf("memory_mb %d is out of range (0 = the policy's job RAM)", c.MemoryMB)
	}
	if c.CPUs < 0 || c.CPUs > 4096 {
		return c, fmt.Errorf("cpus %v is out of range (0 = no cap)", c.CPUs)
	}
	if c.User != "" && !userRe.MatchString(c.User) {
		return c, fmt.Errorf("user %q is not UID or UID:GID", c.User)
	}
	if c.Spool != "" && !filepath.IsAbs(c.Spool) {
		return c, fmt.Errorf("spool %q must be an absolute path", c.Spool)
	}
	return c, nil
}

// Path is where the settings live.
func Path(home string) string { return filepath.Join(home, File) }

// Load reads sandbox.json. A missing file is the default: mode none. A file that cannot be read
// is an error and never a silent fall back to running judged code directly.
func Load(home string) (Config, error) {
	b, err := os.ReadFile(Path(home))
	if errors.Is(err, fs.ErrNotExist) {
		return Config{Mode: ModeNone}, nil
	}
	if err != nil {
		return Config{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", Path(home), err)
	}
	c, err = c.Validate()
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", Path(home), err)
	}
	return c, nil
}

// Save validates and writes sandbox.json.
func Save(home string, c Config) error {
	c, err := c.Validate()
	if err != nil {
		return err
	}
	if c.Spool != "" && store.Overlaps(home, c.Spool) {
		return errors.New("the spool overlaps JM_HOME: it is the folder judged parties write to, so it must live outside the home")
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

// Sandbox is a Config bound to the home it protects.
type Sandbox struct {
	Config Config
	// Home is JM_HOME. It is required in container mode: it is what must never be mounted.
	Home string
	// LookPath finds the engine. nil means exec.LookPath. Tests replace it.
	LookPath func(string) (string, error)
	// NewName names a container. nil means a random name. Tests fix it.
	NewName func() (string, error)
}

// Open loads the settings of a home and fills in the memory cap from its policy.
func Open(home string) (Sandbox, error) {
	c, err := Load(home)
	if err != nil {
		return Sandbox{}, err
	}
	if c.MemoryMB == 0 {
		p, err := policy.Load(home)
		switch {
		case err == nil:
			c.MemoryMB = p.JobRAMMB()
		case c.Image != "" && !errors.Is(err, policy.ErrMissing):
			// A cap may be declared in there. Starting a container without it would be a guess.
			return Sandbox{}, err
		}
	}
	return Sandbox{Config: c, Home: home}, nil
}

// Contained reports whether judged commands run in a container.
func (s Sandbox) Contained() bool { return s.Config.Mode == ModeContainer }

// ErrNoEngine means container mode was asked for and no engine is installed.
var ErrNoEngine = errors.New("no container engine found: neither docker nor podman is on PATH (install one, or name another with: jm judge set -engine NAME)")

// Engine returns the container program to run: the configured one, else docker, else podman.
func (s Sandbox) Engine() (string, error) {
	look := s.LookPath
	if look == nil {
		look = exec.LookPath
	}
	if s.Config.Engine != "" {
		p, err := look(s.Config.Engine)
		if err != nil {
			return "", fmt.Errorf("the configured container engine %q is not on PATH", s.Config.Engine)
		}
		return p, nil
	}
	for _, name := range []string{"docker", "podman"} {
		if p, err := look(name); err == nil {
			return p, nil
		}
	}
	return "", ErrNoEngine
}

// Describe says in one line where judged commands run. It goes into receipts.
func (s Sandbox) Describe() string {
	if !s.Contained() {
		return "none: judged commands run directly on this machine, as the judge's user"
	}
	c := s.Config
	engine := c.Engine
	if p, err := s.Engine(); err == nil {
		engine = strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
	} else if engine == "" {
		engine = "none found"
	}
	net, mem, cpu := "off", "not capped", ""
	if c.Network {
		net = "on"
	}
	if c.MemoryMB > 0 {
		mem = strconv.FormatInt(c.MemoryMB, 10) + " MB"
	}
	if c.CPUs > 0 {
		cpu = ", cpus " + strconv.FormatFloat(c.CPUs, 'f', -1, 64)
	}
	return fmt.Sprintf("container: engine %s, image %s, network %s, memory %s%s", engine, c.Image, net, mem, cpu)
}

// Mount is one host folder made visible in the container.
type Mount struct {
	Host     string
	ReadOnly bool
}

// Spec is a command to run: what, where, with which extra settings, seeing which folders.
type Spec struct {
	Argv []string
	// Dir is the working folder on the host. In container mode it must lie inside a mount.
	Dir string
	// Env is extra KEY=VALUE settings. In container mode these are all the container gets (the
	// judge's own environment is not passed on), and names starting with JM_ are dropped.
	Env    []string
	Mounts []Mount

	// The rest is for `jm box`, which puts a whole agent in a container.

	// Spool is the judge's spool folder on the host. Its requests folder is mounted read-write
	// and its results folder read-only, at fixed paths: a boxed program can ask and can read the
	// answers, and cannot change or remove an answer. The container is told where the spool is
	// and the host path of each mount.
	Spool string
	// Interactive keeps stdin open; TTY also allocates a terminal.
	Interactive, TTY bool
}

// Cmd is what to execute in the end.
type Cmd struct {
	Argv []string
	// Dir and Env are for the process this machine starts. In container mode both are empty:
	// the working folder and the settings travel inside Argv.
	Dir string
	Env []string
	// Stop, when set, force-removes the container. Killing the engine's command-line program
	// does not stop the container it started, so a caller that gives up on a command (a
	// timeout) must run this, or call Kill.
	Stop []string
	// Dropped lists settings that were not passed on because their names start with JM_.
	Dropped []string
}

// Kill force-removes the container of a command that is being abandoned. It does nothing for a
// command that was not contained.
func (c Cmd) Kill() {
	if len(c.Stop) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, c.Stop[0], c.Stop[1:]...).Run()
}

// Command returns what to execute for spec under the configured mode.
func (s Sandbox) Command(spec Spec) (Cmd, error) {
	if len(spec.Argv) == 0 {
		return Cmd{}, errors.New("no command given")
	}
	if !s.Contained() {
		return Cmd{Argv: spec.Argv, Dir: spec.Dir, Env: spec.Env}, nil
	}
	return s.Container(spec)
}

// Container returns the engine command for spec whatever the mode is. `jm box` uses it: a box is
// always a container, and there is no such thing as an unboxed box.
func (s Sandbox) Container(spec Spec) (Cmd, error) {
	if len(spec.Argv) == 0 {
		return Cmd{}, errors.New("no command given")
	}
	if s.Home == "" {
		return Cmd{}, errors.New("sandbox: no JM_HOME given, so it cannot be kept out of the container")
	}
	if s.Config.Image == "" {
		return Cmd{}, errors.New("no container image is set. Choose one that can build and run what is judged, fetch it yourself, then: jm judge set -image NAME")
	}
	engine, err := s.Engine()
	if err != nil {
		return Cmd{}, err
	}
	// Every host path is resolved (links followed) once, checked, and that same resolved path
	// is what the engine is given.
	clean := spec
	clean.Mounts = make([]Mount, len(spec.Mounts))
	for i, m := range spec.Mounts {
		p, err := s.hostDir(m.Host, "mount")
		if err != nil {
			return Cmd{}, err
		}
		clean.Mounts[i] = Mount{Host: p, ReadOnly: m.ReadOnly}
	}
	if spec.Spool != "" {
		if clean.Spool, err = s.hostDir(spec.Spool, "spool"); err != nil {
			return Cmd{}, err
		}
		// Both must exist already: an engine asked to mount a missing folder creates it, as
		// whoever the engine runs as.
		for _, sub := range spoolFolders {
			if st, err := os.Stat(filepath.Join(clean.Spool, sub)); err != nil || !st.IsDir() {
				return Cmd{}, fmt.Errorf("the spool %s has no %s folder: it has not been set up (jm judge status)", spec.Spool, sub)
			}
		}
	}
	if spec.Dir == "" {
		return Cmd{}, errors.New("a contained command needs a working folder inside one of its mounts")
	}
	if clean.Dir, err = store.Resolve(spec.Dir); err != nil {
		return Cmd{}, err
	}
	name, err := s.name()
	if err != nil {
		return Cmd{}, err
	}
	argv, dropped, err := build(engine, s.Config, name, clean)
	if err != nil {
		return Cmd{}, err
	}
	return Cmd{Argv: argv, Stop: []string{engine, "rm", "-f", name}, Dropped: dropped}, nil
}

func (s Sandbox) name() (string, error) {
	if s.NewName != nil {
		return s.NewName()
	}
	r, err := store.RandHex(6)
	return "jm-" + r, err
}

// hostDir checks one folder that is about to be shown to a container.
func (s Sandbox) hostDir(p, what string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%s %q must be an absolute path", what, p)
	}
	r, err := store.Resolve(p)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(r); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s %s is not an existing folder", what, p)
	}
	if filepath.Dir(r) == r {
		return "", fmt.Errorf("%s %s is a whole filesystem: mount the folder that is needed, not everything", what, p)
	}
	if store.Overlaps(s.Home, r) {
		return "", fmt.Errorf("%s %s overlaps JM_HOME: the judge's home is never shown to judged code", what, p)
	}
	// The engine's control socket is the engine: a container that can reach it can start a
	// second container with any folder mounted.
	for _, sock := range engineSockets() {
		if store.Overlaps(r, sock) {
			return "", fmt.Errorf("%s %s contains the container engine's control socket (%s) and cannot be mounted", what, p, sock)
		}
	}
	return r, nil
}

func engineSockets() []string {
	out := []string{"/var/run/docker.sock", "/run/docker.sock", "/run/podman/podman.sock"}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		out = append(out, filepath.Join(d, "docker.sock"), filepath.Join(d, "podman", "podman.sock"))
	}
	if h, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok && h != "" {
		out = append(out, h)
	}
	return out
}

// --- building the command: text only, no file system, the same on every host ---

// hostPath is an absolute host path taken apart, in either spelling.
type hostPath struct {
	win   bool   // a drive letter or \\server form: separators are \ and /, case is ignored
	vol   string // "C:" or `\\` or ""
	parts []string
}

func splitHost(p string) (hostPath, error) {
	var h hostPath
	rest := ""
	switch {
	case len(p) >= 3 && isLetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/'):
		h.win, h.vol, rest = true, strings.ToUpper(p[:1])+":", p[3:]
	case strings.HasPrefix(p, `\\`):
		h.win, h.vol, rest = true, `\\`, p[2:]
	case strings.HasPrefix(p, "/"):
		rest = p[1:]
	default:
		return h, fmt.Errorf("%q is not an absolute path", p)
	}
	fields := strings.Split(rest, "/")
	if h.win {
		fields = strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
	}
	for _, f := range fields {
		switch {
		case f == "" || f == ".":
		case f == "..":
			return h, fmt.Errorf("%q contains \"..\"", p)
		case strings.Contains(f, ":"):
			// HOST:CONTAINER[:ro] is split on colons by the engine. Only a drive letter's colon
			// is understood there.
			return h, fmt.Errorf("%q has a ':' in a folder name, which the engine's -v option cannot carry", p)
		default:
			h.parts = append(h.parts, f)
		}
	}
	return h, nil
}

func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// arg is the path as the engine's -v option takes it. A drive-letter path is written with
// forward slashes (C:/Users/me/work), which the engines accept and which no shell mangles.
func (h hostPath) arg() string {
	switch {
	case h.vol == `\\`:
		return `\\` + strings.Join(h.parts, `\`)
	case h.win:
		return h.vol + "/" + strings.Join(h.parts, "/")
	}
	return "/" + strings.Join(h.parts, "/")
}

// under returns the parts of h below parent, if h is parent or inside it.
func (h hostPath) under(parent hostPath) ([]string, bool) {
	same := func(a, b string) bool { return a == b }
	if h.win {
		same = strings.EqualFold
	}
	if h.win != parent.win || !same(h.vol, parent.vol) || len(h.parts) < len(parent.parts) {
		return nil, false
	}
	for i, p := range parent.parts {
		if !same(p, h.parts[i]) {
			return nil, false
		}
	}
	return h.parts[len(parent.parts):], true
}

// build writes the engine command. Everything it emits is listed here, so that what it never
// emits (--privileged, the host's network, a socket, the host's environment) can be seen at a
// glance and is checked by the tests.
func build(engine string, c Config, name string, spec Spec) (argv, dropped []string, err error) {
	// --pull=never: a missing image is an error, never a silent download.
	a := []string{engine, "run", "--rm", "--pull=never", "--name", name}
	if spec.Interactive {
		a = append(a, "-i")
	}
	if spec.TTY {
		a = append(a, "-t")
	}
	if !c.Network {
		a = append(a, "--network", "none")
	}
	if c.MemoryMB > 0 {
		// The same value for both forbids swap: a job over its RAM is stopped instead of
		// turning the disk into slow memory.
		m := strconv.FormatInt(c.MemoryMB, 10) + "m"
		a = append(a, "--memory", m, "--memory-swap", m)
	}
	if c.CPUs > 0 {
		a = append(a, "--cpus", strconv.FormatFloat(c.CPUs, 'f', -1, 64))
	}
	if c.User != "" {
		a = append(a, "--user", c.User)
	}
	mounts := make([]hostPath, len(spec.Mounts))
	pathMap := map[string]string{}
	for i, m := range spec.Mounts {
		if mounts[i], err = splitHost(m.Host); err != nil {
			return nil, nil, fmt.Errorf("mount: %w", err)
		}
		target := mountRoot + strconv.Itoa(i)
		v := mounts[i].arg() + ":" + target
		if m.ReadOnly {
			v += ":ro"
		}
		a = append(a, "-v", v)
		pathMap[target] = m.Host
	}
	if spec.Spool != "" {
		sp, err := splitHost(spec.Spool)
		if err != nil {
			return nil, nil, fmt.Errorf("spool: %w", err)
		}
		requests, results := sp, sp
		requests.parts = append(append([]string{}, sp.parts...), spoolFolders[0])
		results.parts = append(append([]string{}, sp.parts...), spoolFolders[1])
		a = append(a, "-v", requests.arg()+":"+spoolMount+"/"+spoolFolders[0],
			"-v", results.arg()+":"+spoolMount+"/"+spoolFolders[1]+":ro")
	}
	dir, err := splitHost(spec.Dir)
	if err != nil {
		return nil, nil, fmt.Errorf("working folder: %w", err)
	}
	wd, depth := "", -1
	for i, m := range mounts {
		// The deepest mount that holds the folder wins, so a nested mount is entered as itself.
		if rest, ok := dir.under(m); ok && len(m.parts) > depth {
			wd, depth = path.Join(append([]string{mountRoot + strconv.Itoa(i)}, rest...)...), len(m.parts)
		}
	}
	if wd == "" {
		return nil, nil, fmt.Errorf("the working folder %s is not inside any mounted folder", spec.Dir)
	}
	a = append(a, "-w", wd)
	for _, kv := range spec.Env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !envRe.MatchString(k) {
			return nil, nil, fmt.Errorf("setting %q is not KEY=VALUE", kv)
		}
		if strings.HasPrefix(strings.ToUpper(k), "JM_") {
			dropped = append(dropped, k)
			continue
		}
		// Always KEY=VALUE. A bare KEY would make the engine copy the host's value in.
		a = append(a, "-e", kv)
	}
	if spec.Spool != "" {
		b, err := json.Marshal(pathMap)
		if err != nil {
			return nil, nil, err
		}
		a = append(a, "-e", SpoolEnv+"="+spoolMount, "-e", PathMapEnv+"="+string(b))
	}
	a = append(a, c.Image)
	return append(a, spec.Argv...), dropped, nil
}

// HostPath translates a path as a boxed program sees it (/jm/m0/sub) into the host path of the
// same file, using the map the box was given in JM_PATH_MAP. It is what lets a program in a box
// name a folder in a request to the judge, which runs on the host.
func HostPath(pathMap, p string) (string, bool) {
	var m map[string]string
	if json.Unmarshal([]byte(pathMap), &m) != nil {
		return "", false
	}
	p = path.Clean(p)
	best := ""
	for c := range m {
		if (p == c || strings.HasPrefix(p, c+"/")) && len(c) > len(best) {
			best = c
		}
	}
	if best == "" {
		return "", false
	}
	host := m[best]
	h, err := splitHost(host)
	if err != nil {
		return "", false
	}
	sep := "/"
	if h.win {
		sep = `\`
	}
	return strings.TrimRight(host, `\/`) + strings.ReplaceAll(strings.TrimPrefix(p, best), "/", sep), true
}
