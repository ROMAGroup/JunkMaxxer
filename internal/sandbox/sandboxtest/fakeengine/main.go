// Command fakeengine stands in for docker or podman in tests, on machines that have neither.
//
// It accepts exactly the options internal/sandbox emits and nothing else (an option it does not
// know is an error, so a test notices when the real command line grows), turns the container
// paths back into the host folders they were mounted from, and runs the command right here on
// the host. It isolates nothing: no read-only mounts, no network cut, the host's files all
// visible. What it lets a test prove is the plumbing, that the judge really hands its commands
// to the engine with the right mounts, working folder and settings, and reads the result back.
// Isolation itself is proved only against a real engine (see the Container tests).
//
// Exit codes follow the engines': 125 for trouble in the engine itself, 127 when the command
// does not exist "in the image". An image named "absent" is treated as not pulled.
//
// If FAKE_ENGINE_LOG names a file, every invocation appends its arguments to it as a JSON line.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() { os.Exit(run(os.Args[1:])) }

func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "fakeengine: "+format+"\n", a...)
	return 125
}

func run(args []string) int {
	if p := os.Getenv("FAKE_ENGINE_LOG"); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			b, _ := json.Marshal(args)
			f.Write(append(b, '\n'))
			f.Close()
		}
	}
	if len(args) >= 1 && args[0] == "rm" {
		_ = os.Remove(statePath(args[len(args)-1]))
		return 0
	}
	if len(args) >= 1 && args[0] == "exec" {
		return execIn(args[1:])
	}
	if len(args) == 0 || args[0] != "run" {
		return fail("only run, exec and rm are understood")
	}
	binds := map[string]string{} // container path -> host path
	var workdir, name string
	var env []string
	detached := false
	i := 1
loop:
	for ; i < len(args); i++ {
		a := args[i]
		value := func() string {
			if i++; i < len(args) {
				return args[i]
			}
			return ""
		}
		switch a {
		case "--rm", "--pull=never", "-i", "-t":
		case "-d":
			detached = true
		case "--name":
			name = value()
		case "--network", "--memory", "--memory-swap", "--cpus", "--user":
			value()
		case "-v":
			v := strings.TrimSuffix(value(), ":ro")
			cut := strings.LastIndex(v, ":") // the host side may hold a drive letter's colon
			if cut < 0 {
				return fail("bad -v %q", v)
			}
			binds[v[cut+1:]] = v[:cut]
		case "-w":
			workdir = value()
		case "-e":
			env = append(env, value())
		default:
			if strings.HasPrefix(a, "-") {
				return fail("option %q is not one internal/sandbox is known to emit", a)
			}
			break loop
		}
	}
	if i >= len(args)-1 {
		return fail("no image or no command")
	}
	image, argv := args[i], args[i+1:]
	if image == "absent" {
		return fail("image %q is not present and --pull=never was given", image)
	}
	if detached {
		// A session: remember its mounts for later exec calls, start nothing.
		b, _ := json.Marshal(binds)
		if err := os.WriteFile(statePath(name), b, 0o600); err != nil {
			return fail("%v", err)
		}
		fmt.Println(name)
		return 0
	}
	return runOnHost(binds, workdir, env, argv)
}

// statePath is where a detached "container" keeps its mount table.
func statePath(name string) string {
	return filepath.Join(os.TempDir(), "fakeengine-"+filepath.Base(name)+".json")
}

func execIn(args []string) int {
	var workdir string
	var env []string
	i := 0
	for ; i < len(args); i++ {
		switch args[i] {
		case "-w":
			i++
			workdir = args[i]
			continue
		case "-e":
			i++
			env = append(env, args[i])
			continue
		}
		break
	}
	if i >= len(args)-1 {
		return fail("exec: no container or no command")
	}
	b, err := os.ReadFile(statePath(args[i]))
	if err != nil {
		return fail("no such container: %s", args[i])
	}
	binds := map[string]string{}
	if err := json.Unmarshal(b, &binds); err != nil {
		return fail("%v", err)
	}
	return runOnHost(binds, workdir, env, args[i+1:])
}

func runOnHost(binds map[string]string, workdir string, env, argv []string) int {
	dir := ""
	for c, h := range binds {
		if workdir == c || strings.HasPrefix(workdir, c+"/") {
			dir = filepath.Join(h, filepath.FromSlash(strings.TrimPrefix(workdir, c)))
		}
	}
	if dir == "" {
		return fail("working folder %q is not inside a mount", workdir)
	}
	name := argv[0]
	if strings.ContainsAny(name, `/\`) && !filepath.IsAbs(name) {
		name = filepath.Join(dir, name) // a relative program is relative to the working folder
	}
	cmd := exec.Command(name, argv[1:]...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "JM_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	fmt.Fprintf(os.Stderr, "fakeengine: %v\n", err)
	return 127
}
