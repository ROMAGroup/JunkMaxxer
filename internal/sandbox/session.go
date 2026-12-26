package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"strings"
	"time"

	"junkmaxxer/internal/store"
)

// A Session is one container kept alive so that many commands can run in it.
//
// Starting a container for every command was measured on a real engine (Linux CI runner,
// 2026-12-21) at about 0.18 s each. For a lab experiment that is worse than slow: the same
// program that was 49.9% faster when timed directly measured as 41.7% faster when each run also
// paid a container start, because a fixed cost added to both sides shrinks the ratio between
// them. With a session the container starts once and each run is an `exec` into it, which costs
// far less and can be measured and subtracted (see judge.LabSessions).
//
// A session has the same walls as a one-off container: the same mounts and nothing else, no
// network unless configured, the memory cap, never JM_HOME.

// keepAlive is a command that does nothing forever and exists in every ordinary image.
var keepAlive = []string{"tail", "-f", "/dev/null"}

type Session struct {
	engine string
	name   string
	mounts []hostPath
}

// Start launches the container. mounts and dir are checked exactly as for a single command.
func (s Sandbox) Start(mounts []Mount, dir string) (*Session, error) {
	c, err := s.Container(Spec{Argv: keepAlive, Dir: dir, Mounts: mounts})
	if err != nil {
		return nil, err
	}
	if len(c.Argv) < 2 || c.Argv[1] != "run" || len(c.Stop) != 4 {
		return nil, errors.New("sandbox: unexpected engine command shape")
	}
	se := &Session{engine: c.Argv[0], name: c.Stop[3]}
	for _, m := range mounts {
		r, err := s.hostDir(m.Host, "mount")
		if err != nil {
			return nil, err
		}
		hp, err := splitHost(r)
		if err != nil {
			return nil, err
		}
		se.mounts = append(se.mounts, hp)
	}
	argv := append([]string{c.Argv[0], "run", "-d"}, c.Argv[2:]...)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("could not start a container from the image (it needs `tail`): %w: %s", err, firstLine(out.String()))
	}
	return se, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	line, _, _ := strings.Cut(s, "\n")
	if len(line) > 300 {
		line = line[:300]
	}
	return line
}

// Exec returns the command that runs argv inside the session, in dir (a host folder inside one of
// the session's mounts), with the given extra settings. As everywhere in this package, the
// judge's environment is not passed on and names starting with JM_ are dropped.
func (se *Session) Exec(argv []string, dir string, env []string) (Cmd, error) {
	if len(argv) == 0 {
		return Cmd{}, errors.New("no command given")
	}
	r, err := store.Resolve(dir)
	if err != nil {
		return Cmd{}, err
	}
	d, err := splitHost(r)
	if err != nil {
		return Cmd{}, fmt.Errorf("working folder: %w", err)
	}
	wd, depth := "", -1
	for i, m := range se.mounts {
		if rest, ok := d.under(m); ok && len(m.parts) > depth {
			wd, depth = path.Join(append([]string{fmt.Sprint(mountRoot, i)}, rest...)...), len(m.parts)
		}
	}
	if wd == "" {
		return Cmd{}, fmt.Errorf("the working folder %s is not inside any folder mounted in this session", dir)
	}
	a := []string{se.engine, "exec", "-w", wd}
	var dropped []string
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !envRe.MatchString(k) {
			return Cmd{}, fmt.Errorf("setting %q is not KEY=VALUE", kv)
		}
		if strings.HasPrefix(strings.ToUpper(k), "JM_") {
			dropped = append(dropped, k)
			continue
		}
		a = append(a, "-e", kv)
	}
	a = append(a, se.name)
	// Stop removes the whole session: a command that will not end takes its container with it.
	return Cmd{Argv: append(a, argv...), Stop: []string{se.engine, "rm", "-f", se.name}, Dropped: dropped}, nil
}

// Close removes the container.
func (se *Session) Close() {
	Cmd{Stop: []string{se.engine, "rm", "-f", se.name}}.Kill()
}

// Warm describes how to build an image that already holds what every check would otherwise
// rebuild.
//
// Measured on a real engine: `jm check` on a one-test Go module took 1.1 s directly and 11.7 s in
// a container, every time, because a fresh container has an empty build cache and compiles the
// standard library again. Keeping a writable cache between checks would be faster still, but a
// judged test could plant entries in it for the next check to trust. Baking the cache into an
// image layer has neither problem: the layer is read-only, and each container's writes go to its
// own throwaway layer.
type Warm struct {
	Argv       []string // the engine command; Dockerfile is its standard input
	Dockerfile string
	Tag        string
}

// defaultWarm prebuilds what the Go checks need, when the image has Go, and is a no-op otherwise.
//
// Vet's facts about the standard library come from vetting one package that imports all of it, once
// as `go vet` and once as `go test`, which vets with other settings and keeps its facts apart.
// `go vet std` is not the same: it looks for mistakes in the standard library itself, which takes
// longer, leaves out what `go test` asks for, and since Go added "vetxonly" to the key of a cached
// result, leaves nothing that a check of another package can use.
const defaultWarm = `if command -v go >/dev/null 2>&1; then go build std && d=$(mktemp -d) && cd "$d" && echo "module warm" > go.mod && ` +
	`(echo "package warm"; go list std | grep -vE '(^|/)(internal|vendor)(/|$)' | sed 's/.*/import _ "&"/') > warm.go && ` +
	`echo "package warm" > warm_test.go && go vet . && go test . && cd / && rm -rf "$d"; fi`

// WarmImage plans the build of a warmed image from base. extra are additional shell commands to
// run in it (for example fetching a project's dependencies). Nothing judged is run or copied in.
func (s Sandbox) WarmImage(base string, extra []string) (Warm, error) {
	if !imageRe.MatchString(base) {
		return Warm{}, fmt.Errorf("image name %q is not valid", base)
	}
	engine, err := s.Engine()
	if err != nil {
		return Warm{}, err
	}
	var df strings.Builder
	fmt.Fprintf(&df, "FROM %s\n", base)
	for _, c := range append([]string{defaultWarm}, extra...) {
		if strings.ContainsAny(c, "\n\r") || strings.TrimSpace(c) == "" {
			return Warm{}, errors.New("a warm-up command must be one non-empty line")
		}
		fmt.Fprintf(&df, "RUN %s\n", c)
	}
	h := sha256.Sum256([]byte(df.String()))
	tag := "jm-judge:" + hex.EncodeToString(h[:6])
	return Warm{Argv: []string{engine, "build", "-t", tag, "-"}, Dockerfile: df.String(), Tag: tag}, nil
}
