package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/sandbox/sandboxtest"
)

func found(names ...string) func(string) (string, error) {
	return func(n string) (string, error) {
		if slices.Contains(names, n) {
			return "/usr/bin/" + n, nil
		}
		return "", errors.New("not found")
	}
}

func fixedName() (string, error) { return "jm-test", nil }

func TestEngineIsDetectedNotAssumed(t *testing.T) {
	cases := []struct {
		name, configured string
		look             func(string) (string, error)
		want, wantErr    string
	}{
		{"docker is preferred", "", found("docker", "podman"), "/usr/bin/docker", ""},
		{"podman when there is no docker", "", found("podman"), "/usr/bin/podman", ""},
		{"neither", "", found(), "", "neither docker nor podman"},
		{"a configured engine is used", "nerdctl", found("docker", "nerdctl"), "/usr/bin/nerdctl", ""},
		{"a configured engine that is missing is not replaced by another", "nerdctl", found("docker"), "", `"nerdctl" is not on PATH`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Sandbox{Config: Config{Engine: c.configured}, LookPath: c.look}.Engine()
			if got != c.want || (err == nil) != (c.wantErr == "") || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

// knownOptions is everything build may put before the image. An option outside it fails every
// table case below, which is what keeps --privileged and its relatives out for good.
var knownOptions = map[string]int{ // option -> number of values it takes
	"--rm": 0, "--pull=never": 0, "-i": 0, "-t": 0,
	"--name": 1, "--network": 1, "--memory": 1, "--memory-swap": 1, "--cpus": 1, "--user": 1,
	"-v": 1, "-w": 1, "-e": 1,
}

// audit checks an engine command against the rules that must hold for every command.
func audit(t *testing.T, argv []string, image string) {
	t.Helper()
	if len(argv) < 3 || argv[1] != "run" {
		t.Fatalf("not an engine run: %q", argv)
	}
	i := 2
	for ; i < len(argv) && argv[i] != image; i++ {
		n, ok := knownOptions[argv[i]]
		if !ok {
			t.Fatalf("option %q is not on the list of options a sandbox may use: %q", argv[i], argv)
		}
		val := ""
		if n == 1 {
			i++
			val = argv[i]
		}
		switch argv[i-n] {
		case "--network":
			if val != "none" {
				t.Errorf("--network %s: the only network setting ever written is none", val)
			}
		case "-e":
			if !strings.Contains(val, "=") {
				t.Errorf("-e %s would copy the host's value into the container", val)
			}
			if k, _, _ := strings.Cut(val, "="); strings.HasPrefix(strings.ToUpper(k), "JM_") && k != SpoolEnv && k != PathMapEnv {
				t.Errorf("-e %s: a JM_ setting reached the container", val)
			}
		case "-v":
			if strings.Contains(val, ".sock") {
				t.Errorf("-v %s mounts a socket", val)
			}
			if !strings.Contains(val, ":/jm/") {
				t.Errorf("-v %s does not map to a fixed /jm path", val)
			}
		}
	}
	if i == len(argv) {
		t.Fatalf("no image %q in %q", image, argv)
	}
	if !slices.Contains(argv[:i], "--rm") || !slices.Contains(argv[:i], "--pull=never") {
		t.Errorf("missing --rm or --pull=never: %q", argv)
	}
}

func TestBuildOnBothPathSpellings(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		spec Spec
		want []string // everything after "ENGINE run --rm --pull=never --name jm-test"
		drop []string
	}{
		{
			name: "posix: a read-only repository, capped, no network",
			cfg:  Config{Image: "golang:1.24", MemoryMB: 2048, CPUs: 1.5},
			spec: Spec{Argv: []string{"go", "test", "./..."}, Dir: "/home/me/repo/pkg/sub",
				Mounts: []Mount{{Host: "/home/me/repo", ReadOnly: true}},
				Env:    []string{"GOFLAGS=-p=1", "JM_HOME=/home/me/.config/junkmaxxer", "jm_seed=7"}},
			want: []string{"--network", "none", "--memory", "2048m", "--memory-swap", "2048m", "--cpus", "1.5",
				"-v", "/home/me/repo:/jm/m0:ro", "-w", "/jm/m0/pkg/sub", "-e", "GOFLAGS=-p=1",
				"golang:1.24", "go", "test", "./..."},
			drop: []string{"JM_HOME", "jm_seed"},
		},
		{
			name: "windows: drive letters, backslashes, case; a relative program stays relative",
			cfg:  Config{Image: "img"},
			spec: Spec{Argv: []string{"./app.exe", "-n", "3"}, Dir: `c:\users\ME\work\app\`,
				Mounts: []Mount{{Host: `C:\Users\me\work`}, {Host: `D:\data\`, ReadOnly: true}}},
			want: []string{"--network", "none", "-v", "C:/Users/me/work:/jm/m0", "-v", "D:/data:/jm/m1:ro",
				"-w", "/jm/m0/app", "img", "./app.exe", "-n", "3"},
		},
		{
			name: "windows written with forward slashes, working in the mount's own root",
			cfg:  Config{Image: "img"},
			spec: Spec{Argv: []string{"make"}, Dir: "c:/src/app", Mounts: []Mount{{Host: "c:/src/app", ReadOnly: true}}},
			want: []string{"--network", "none", "-v", "C:/src/app:/jm/m0:ro", "-w", "/jm/m0", "img", "make"},
		},
		{
			name: "network on means the engine's default network, never the host's",
			cfg:  Config{Image: "img", Network: true, User: "1000:1000"},
			spec: Spec{Argv: []string{"true"}, Dir: "/w", Mounts: []Mount{{Host: "/w"}}},
			want: []string{"--user", "1000:1000", "-v", "/w:/jm/m0", "-w", "/jm/m0", "img", "true"},
		},
		{
			name: "the deepest mount that holds the working folder is the one entered",
			cfg:  Config{Image: "img"},
			spec: Spec{Argv: []string{"ls"}, Dir: "/a/b/c", Mounts: []Mount{{Host: "/a", ReadOnly: true}, {Host: "/a/b"}}},
			want: []string{"--network", "none", "-v", "/a:/jm/m0:ro", "-v", "/a/b:/jm/m1", "-w", "/jm/m1/c", "img", "ls"},
		},
		{
			name: "a box (posix): terminal, spool, and the map back to host paths",
			cfg:  Config{Image: "agent:1", Network: true},
			spec: Spec{Argv: []string{"agent", "--go"}, Dir: "/home/me/work", Mounts: []Mount{{Host: "/home/me/work"}},
				Spool: "/home/me/.config/junkmaxxer-spool", Interactive: true, TTY: true, Env: []string{"API_KEY=k", "JM_SPOOL=/elsewhere"}},
			want: []string{"-i", "-t", "-v", "/home/me/work:/jm/m0",
				"-v", "/home/me/.config/junkmaxxer-spool/requests:/jm/spool/requests",
				"-v", "/home/me/.config/junkmaxxer-spool/results:/jm/spool/results:ro",
				"-w", "/jm/m0", "-e", "API_KEY=k", "-e", "JM_SPOOL=/jm/spool", "-e", `JM_PATH_MAP={"/jm/m0":"/home/me/work"}`,
				"agent:1", "agent", "--go"},
			drop: []string{"JM_SPOOL"},
		},
		{
			name: "a box (windows)",
			cfg:  Config{Image: "agent:1"},
			spec: Spec{Argv: []string{"agent"}, Dir: `C:\Users\me\work`, Mounts: []Mount{{Host: `C:\Users\me\work`}},
				Spool: `C:\Users\me\AppData\Roaming\junkmaxxer-spool`, Interactive: true},
			want: []string{"-i", "--network", "none", "-v", "C:/Users/me/work:/jm/m0",
				"-v", "C:/Users/me/AppData/Roaming/junkmaxxer-spool/requests:/jm/spool/requests",
				"-v", "C:/Users/me/AppData/Roaming/junkmaxxer-spool/results:/jm/spool/results:ro", "-w", "/jm/m0",
				"-e", "JM_SPOOL=/jm/spool", "-e", `JM_PATH_MAP={"/jm/m0":"C:\\Users\\me\\work"}`, "agent:1", "agent"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, dropped, err := build("/usr/bin/docker", c.cfg, "jm-test", c.spec)
			if err != nil {
				t.Fatal(err)
			}
			want := append([]string{"/usr/bin/docker", "run", "--rm", "--pull=never", "--name", "jm-test"}, c.want...)
			if !slices.Equal(got, want) {
				t.Errorf("\n got %q\nwant %q", got, want)
			}
			if !slices.Equal(dropped, c.drop) {
				t.Errorf("dropped %q, want %q", dropped, c.drop)
			}
			audit(t, got, c.cfg.Image)
		})
	}
}

func TestBuildRefuses(t *testing.T) {
	ok := []Mount{{Host: "/w"}}
	cases := []struct {
		name string
		spec Spec
		want string
	}{
		{"a working folder outside every mount", Spec{Dir: "/elsewhere", Mounts: ok}, "not inside any mounted folder"},
		{"a working folder beside a mount with the same prefix", Spec{Dir: "/w2", Mounts: ok}, "not inside any mounted folder"},
		{"a working folder on another drive", Spec{Dir: `D:\w`, Mounts: []Mount{{Host: `C:\w`}}}, "not inside any mounted folder"},
		{"posix paths differing only in case are different folders", Spec{Dir: "/W", Mounts: ok}, "not inside any mounted folder"},
		{"a relative mount", Spec{Dir: "/w", Mounts: []Mount{{Host: "work"}}}, "not an absolute path"},
		{"a mount that climbs", Spec{Dir: "/w", Mounts: []Mount{{Host: "/w/../etc"}}}, `".."`},
		{"a colon the engine would read as a separator", Spec{Dir: "/w", Mounts: []Mount{{Host: "/w/a:/jm/m9"}}}, "':'"},
		{"a setting that is not KEY=VALUE", Spec{Dir: "/w", Mounts: ok, Env: []string{"JUSTAKEY"}}, "not KEY=VALUE"},
		{"a setting whose name is an option", Spec{Dir: "/w", Mounts: ok, Env: []string{"--privileged=1"}}, "not KEY=VALUE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.spec.Argv = []string{"true"}
			got, _, err := build("docker", Config{Image: "img"}, "n", c.spec)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %q, %v; want an error with %q", got, err, c.want)
			}
		})
	}
}

func container(home string) Sandbox {
	return Sandbox{Config: Config{Mode: ModeContainer, Image: "img"}, Home: home, LookPath: found("docker"), NewName: fixedName}
}

func TestHomeIsNeverMounted(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "the-judges-home")
	inside := filepath.Join(home, "gate")
	work := t.TempDir()
	for _, d := range []string{inside, filepath.Join(work, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(work, "link-to-home")
	linked := os.Symlink(home, link) == nil // not every system lets a test make links
	sb := container(home)
	argv := []string{"true"}

	cases := []struct {
		name string
		spec Spec
		skip bool
	}{
		{"the home itself", Spec{Argv: argv, Dir: home, Mounts: []Mount{{Host: home, ReadOnly: true}}}, false},
		{"a folder inside the home", Spec{Argv: argv, Dir: inside, Mounts: []Mount{{Host: inside, ReadOnly: true}}}, false},
		{"a folder that contains the home", Spec{Argv: argv, Dir: parent, Mounts: []Mount{{Host: parent}}}, false},
		{"the home as a second mount", Spec{Argv: argv, Dir: work, Mounts: []Mount{{Host: work}, {Host: home, ReadOnly: true}}}, false},
		{"the home through a link", Spec{Argv: argv, Dir: work, Mounts: []Mount{{Host: work}, {Host: link}}}, !linked},
		{"the home as the spool", Spec{Argv: argv, Dir: work, Mounts: []Mount{{Host: work}}, Spool: inside}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.skip {
				t.Skip("this system did not let the test create a link")
			}
			for _, f := range []func(Spec) (Cmd, error){sb.Command, sb.Container} {
				cmd, err := f(c.spec)
				if err == nil || !strings.Contains(err.Error(), "overlaps JM_HOME") {
					t.Fatalf("got %q, %v; want a refusal that names JM_HOME", cmd.Argv, err)
				}
			}
		})
	}

	// The same sandbox does accept the work folder, and nothing of the home is in the result.
	cmd, err := sb.Command(Spec{Argv: argv, Dir: filepath.Join(work, "sub"), Mounts: []Mount{{Host: work}}, Env: []string{"JM_HOME=" + home}})
	if err != nil {
		t.Fatal(err)
	}
	audit(t, cmd.Argv, "img")
	if joined := strings.ToLower(strings.Join(cmd.Argv, "\x00")); strings.Contains(joined, "the-judges-home") {
		t.Fatalf("the home's path appears in the command: %q", cmd.Argv)
	}
	if !slices.Equal(cmd.Dropped, []string{"JM_HOME"}) || cmd.Dir != "" || cmd.Env != nil {
		t.Fatalf("dropped %q, dir %q, env %q", cmd.Dropped, cmd.Dir, cmd.Env)
	}
	if !slices.Equal(cmd.Argv[len(cmd.Argv)-4:], []string{"-w", "/jm/m0/sub", "img", "true"}) {
		t.Fatalf("working folder not translated: %q", cmd.Argv)
	}
	if !slices.Equal(cmd.Stop, []string{"/usr/bin/docker", "rm", "-f", "jm-test"}) {
		t.Fatalf("stop command %q", cmd.Stop)
	}
}

func TestContainerRefusals(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	file := filepath.Join(work, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	runtimeDir, spoolless := t.TempDir(), t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv("DOCKER_HOST", "")
	good := Spec{Argv: []string{"true"}, Dir: work, Mounts: []Mount{{Host: work}}}
	with := func(f func(*Sandbox, *Spec)) (Sandbox, Spec) {
		sb, spec := container(home), good
		spec.Mounts = slices.Clone(good.Mounts)
		f(&sb, &spec)
		return sb, spec
	}
	root := filepath.VolumeName(work) + string(filepath.Separator)
	cases := []struct {
		name string
		edit func(*Sandbox, *Spec)
		want string
	}{
		{"no image: nothing is chosen or pulled for the operator", func(s *Sandbox, _ *Spec) { s.Config.Image = "" }, "jm judge set -image"},
		{"no engine", func(s *Sandbox, _ *Spec) { s.LookPath = found() }, "neither docker nor podman"},
		{"no home to protect", func(s *Sandbox, _ *Spec) { s.Home = "" }, "no JM_HOME"},
		{"no command", func(_ *Sandbox, p *Spec) { p.Argv = nil }, "no command"},
		{"no working folder", func(_ *Sandbox, p *Spec) { p.Dir = "" }, "working folder"},
		{"a relative mount", func(_ *Sandbox, p *Spec) { p.Mounts[0].Host = "work" }, "absolute"},
		{"a mount that does not exist", func(_ *Sandbox, p *Spec) { p.Mounts[0].Host = filepath.Join(work, "missing") }, "not an existing folder"},
		{"a file as a mount", func(_ *Sandbox, p *Spec) { p.Mounts[0].Host = file }, "not an existing folder"},
		{"a whole filesystem", func(_ *Sandbox, p *Spec) { p.Mounts = append(p.Mounts, Mount{Host: root, ReadOnly: true}) }, "whole filesystem"},
		{"the folder holding the engine's socket", func(_ *Sandbox, p *Spec) { p.Mounts = append(p.Mounts, Mount{Host: runtimeDir}) }, "control socket"},
		{"a working folder outside the mounts", func(_ *Sandbox, p *Spec) { p.Dir = runtimeDir }, "not inside any mounted folder"},
		{"a spool that was never set up", func(_ *Sandbox, p *Spec) { p.Spool = spoolless }, "has not been set up"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sb, spec := with(c.edit)
			cmd, err := sb.Container(spec)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %q, %v; want an error with %q", cmd.Argv, err, c.want)
			}
		})
	}
	if _, err := container(home).Container(good); err != nil {
		t.Fatalf("the unedited command must be accepted: %v", err)
	}

	// A box: the work folder, and the spool split in two so that answers cannot be altered.
	spool := t.TempDir()
	for _, d := range spoolFolders {
		if err := os.Mkdir(filepath.Join(spool, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	box := good
	box.Spool, box.Interactive = spool, true
	cmd, err := container(home).Container(box)
	if err != nil {
		t.Fatal(err)
	}
	audit(t, cmd.Argv, "img")
	line := strings.Join(cmd.Argv, " ")
	for _, want := range []string{"/requests:/jm/spool/requests -v ", "/results:/jm/spool/results:ro ", "-e JM_SPOOL=/jm/spool ", `-e JM_PATH_MAP={"/jm/m0":`, " -i "} {
		if !strings.Contains(line, want) {
			t.Errorf("a box's command lacks %q: %s", want, line)
		}
	}
}

func TestModeNoneChangesNothing(t *testing.T) {
	// No engine, no image, no home: none needs none of them, because it does nothing.
	sb := Sandbox{Config: Config{Mode: ModeNone}, LookPath: found()}
	spec := Spec{Argv: []string{"./app.exe", "-x"}, Dir: "some/dir", Env: []string{"A=1", "JM_SEED=2"}, Mounts: []Mount{{Host: "ignored"}}}
	cmd, err := sb.Command(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cmd.Argv, spec.Argv) || cmd.Dir != spec.Dir || !slices.Equal(cmd.Env, spec.Env) || cmd.Stop != nil {
		t.Fatalf("%+v", cmd)
	}
	cmd.Kill() // must be harmless when there is no container
	if sb.Contained() || !strings.HasPrefix(sb.Describe(), "none") {
		t.Fatal(sb.Describe())
	}
	// A box is a container whatever the mode says: it must refuse rather than run unboxed.
	if _, err := sb.Container(Spec{Argv: []string{"agent"}, Dir: "x"}); err == nil {
		t.Fatal("Container must not produce a command without a home, an image and an engine")
	}
}

func TestConfigFile(t *testing.T) {
	home := t.TempDir()
	c, err := Load(home)
	if err != nil || c.Mode != ModeNone || c.Image != "" || c.Network {
		t.Fatalf("with no file the default is none, no image, no network: %+v, %v", c, err)
	}
	spool := filepath.Join(t.TempDir(), "spool")
	want := Config{Mode: ModeContainer, Engine: "podman", Image: "golang:1.24", MemoryMB: 1024, CPUs: 2, User: "1000:1000", Spool: spool}
	if err := Save(home, want); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(home); err != nil || got != want {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(home, "sandbox.json")); err != nil {
		t.Fatal("the settings live in JM_HOME/sandbox.json")
	}

	bad := []struct {
		name string
		c    Config
		want string
	}{
		{"unknown mode", Config{Mode: "vm"}, "not known"},
		{"container without an image", Config{Mode: ModeContainer}, "needs an image"},
		{"an image that is an option", Config{Mode: ModeContainer, Image: "--privileged"}, "not an image name"},
		{"an image with a space", Config{Image: "img --privileged"}, "not an image name"},
		{"an engine that is an option", Config{Engine: "-x"}, "not a program name"},
		{"negative memory", Config{MemoryMB: -1}, "out of range"},
		{"negative cpus", Config{CPUs: -1}, "out of range"},
		{"a user that is an option", Config{User: "0 --privileged"}, "not UID"},
		{"a relative spool", Config{Spool: "spool"}, "absolute"},
		{"a spool inside the home", Config{Spool: filepath.Join(home, "spool")}, "overlaps JM_HOME"},
		{"the home inside the spool", Config{Spool: filepath.Dir(home)}, "overlaps JM_HOME"},
	}
	for _, b := range bad {
		t.Run(b.name, func(t *testing.T) {
			if err := Save(home, b.c); err == nil || !strings.Contains(err.Error(), b.want) {
				t.Fatalf("%v; want an error with %q", err, b.want)
			}
		})
	}
	if got, _ := Load(home); got != want {
		t.Fatal("a refused save must leave the file as it was")
	}

	// A file that cannot be understood is an error, not a quiet return to running directly.
	for _, text := range []string{`{"mode":"container","image":"i","privileged":true}`, `{"mode":"container"}`, `not json`} {
		if err := os.WriteFile(Path(home), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if c, err := Load(home); err == nil {
			t.Fatalf("%s was accepted as %+v", text, c)
		}
		if _, err := Open(home); err == nil {
			t.Fatalf("Open accepted %s", text)
		}
	}
}

func TestOpenTakesTheMemoryCapFromThePolicy(t *testing.T) {
	home := t.TempDir()
	if sb, err := Open(home); err != nil || sb.Config.MemoryMB != 0 || sb.Home != home {
		t.Fatalf("no policy: no cap is invented: %+v, %v", sb, err)
	}
	policyJSON := `{"ram_budget_mb": 4096, "cache_reserve_mb": 1024, "scratch_budget_gb": 10}`
	if err := os.WriteFile(filepath.Join(home, "policy.json"), []byte(policyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if sb, err := Open(home); err != nil || sb.Config.MemoryMB != 3072 {
		t.Fatalf("want the policy's job RAM (budget minus cache reserve): %+v, %v", sb.Config, err)
	}
	if err := Save(home, Config{MemoryMB: 512}); err != nil {
		t.Fatal(err)
	}
	if sb, _ := Open(home); sb.Config.MemoryMB != 512 {
		t.Fatalf("an explicit cap wins: %+v", sb.Config)
	}
}

func TestHostPath(t *testing.T) {
	posix := `{"/jm/m0":"/home/me/work","/jm/m1":"/data"}`
	win := `{"/jm/m0":"C:\\Users\\me\\work"}`
	cases := []struct {
		m, in, want string
		ok          bool
	}{
		{posix, "/jm/m0", "/home/me/work", true},
		{posix, "/jm/m0/a/b", "/home/me/work/a/b", true},
		{posix, "/jm/m0/a/../b/", "/home/me/work/b", true},
		{posix, "/jm/m1/x", "/data/x", true},
		{posix, "/jm/m0/../m1/x", "/data/x", true},
		{posix, "/jm/m00/x", "", false},
		{posix, "/etc/passwd", "", false},
		{posix, "/jm/spool/requests", "", false},
		{win, "/jm/m0/variant/src", `C:\Users\me\work\variant\src`, true},
		{win, "/jm/m0", `C:\Users\me\work`, true},
		{"not json", "/jm/m0", "", false},
		{"", "/jm/m0", "", false},
	}
	for _, c := range cases {
		if got, ok := HostPath(c.m, c.in); got != c.want || ok != c.ok {
			t.Errorf("HostPath(%s, %s) = %q, %v; want %q, %v", c.m, c.in, got, ok, c.want, c.ok)
		}
	}
}

func execute(t *testing.T, c Cmd, timeout time.Duration) (string, int, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return out.String(), -1, true
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%q: %v", c.Argv, err)
	}
	return out.String(), cmd.ProcessState.ExitCode(), false
}

// The stand-in engine runs the command on the host, so this proves the plumbing only: the
// command reaches the engine, the working folder is translated there and back, settings arrive,
// and the exit status and output come back.
func TestCommandThroughTheStandInEngine(t *testing.T) {
	engine, log := sandboxtest.FakeEngine(t)
	home, work := filepath.Join(t.TempDir(), "the-judges-home"), t.TempDir()
	sub := filepath.Join(work, "mod", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	gomod := filepath.Join(work, "mod", "go.mod")
	if err := os.WriteFile(gomod, []byte("module standin\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sb := Sandbox{Config: Config{Mode: ModeContainer, Image: "img", MemoryMB: 512, CPUs: 1}, Home: home,
		LookPath: func(string) (string, error) { return engine, nil }}
	t.Setenv("JM_HOME", home)
	t.Setenv("GOFLAGS", "")

	// `go env GOMOD` prints the go.mod of the folder it runs in.
	cmd, err := sb.Command(Spec{Argv: []string{"go", "env", "GOMOD"}, Dir: sub, Mounts: []Mount{{Host: work, ReadOnly: true}}})
	if err != nil {
		t.Fatal(err)
	}
	out, code, _ := execute(t, cmd, time.Minute)
	got, err1 := os.Stat(strings.TrimSpace(out))
	want, err2 := os.Stat(gomod)
	if code != 0 || err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Fatalf("exit %d, output %q: the command did not run in the translated working folder", code, out)
	}

	// Settings arrive, JM_ ones do not, and a failing command's status comes back.
	cmd, err = sb.Command(Spec{Argv: []string{"go", "env", "GOFLAGS", "JM_HOME"}, Dir: sub, Mounts: []Mount{{Host: work}},
		Env: []string{"GOFLAGS=-mod=mod", "JM_HOME=" + home}})
	if err != nil {
		t.Fatal(err)
	}
	if out, code, _ := execute(t, cmd, time.Minute); code != 0 || !strings.Contains(out, "-mod=mod") || strings.Contains(out, "the-judges-home") {
		t.Fatalf("exit %d, output %q", code, out)
	}
	cmd, _ = sb.Command(Spec{Argv: []string{"go", "no-such-subcommand"}, Dir: sub, Mounts: []Mount{{Host: work}}})
	if _, code, _ := execute(t, cmd, time.Minute); code == 0 {
		t.Fatal("a failing command must fail through the sandbox too")
	}
	cmd, _ = sb.Command(Spec{Argv: []string{"no-such-program-in-the-image"}, Dir: sub, Mounts: []Mount{{Host: work}}})
	if _, code, _ := execute(t, cmd, time.Minute); code != 127 {
		t.Fatalf("a missing program is exit 127, got %d", code)
	}

	calls := sandboxtest.Calls(t, log)
	if len(calls) != 4 {
		t.Fatalf("the engine was started %d times, want 4", len(calls))
	}
	for _, c := range calls {
		audit(t, append([]string{engine}, c...), "img")
	}
	first := strings.Join(calls[0], " ")
	for _, want := range []string{"--network none", "--memory 512m --memory-swap 512m", "--cpus 1", ":/jm/m0:ro", "-w /jm/m0/mod/pkg img go env GOMOD"} {
		if !strings.Contains(first, want) {
			t.Errorf("the engine was not given %q: %s", want, first)
		}
	}
}

// TestContainerIsolation runs real containers. It needs docker or podman on PATH and an image
// with a shell and busybox tools (JM_TEST_CONTAINER_IMAGE=alpine, pulled beforehand: the
// sandbox never pulls). Without both it is skipped, which is the case on machines with no
// engine; CI runs it on Linux.
func TestContainerIsolation(t *testing.T) {
	image := os.Getenv("JM_TEST_CONTAINER_IMAGE")
	if image == "" {
		t.Skip("JM_TEST_CONTAINER_IMAGE is not set: the real-container test was not run")
	}
	home, work, data := filepath.Join(t.TempDir(), "the-judges-home"), t.TempDir(), t.TempDir()
	sb := Sandbox{Config: Config{Mode: ModeContainer, Image: image, MemoryMB: 256, CPUs: 1}, Home: home}
	engine, err := sb.Engine()
	if err != nil {
		t.Skip("no container engine on PATH: the real-container test was not run")
	}
	write := func(dir, rel, text string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(home, "jm-home-secret-file", "the signing key")
	write(work, "sub/hello.txt", "hello from the host")
	write(work, "jm-work-visible-file", "x")
	write(data, "data.txt", "read me")
	t.Setenv("JM_HOME", home)
	t.Setenv("HOST_ONLY_SETTING", "must-not-arrive")
	mounts := []Mount{{Host: work}, {Host: data, ReadOnly: true}}
	sh := func(sb Sandbox, dir, script string, env ...string) (string, int) {
		t.Helper()
		cmd, err := sb.Command(Spec{Argv: []string{"sh", "-c", script}, Dir: dir, Mounts: mounts, Env: env})
		if err != nil {
			t.Fatal(err)
		}
		out, code, timedOut := execute(t, cmd, 3*time.Minute)
		if timedOut {
			cmd.Kill()
			t.Fatalf("timed out: %s\n%s", script, out)
		}
		return out, code
	}

	t.Run("the working folder is the mount, translated", func(t *testing.T) {
		out, code := sh(sb, filepath.Join(work, "sub"), "pwd && cat hello.txt")
		if code != 0 || !strings.Contains(out, "/jm/m0/sub") || !strings.Contains(out, "hello from the host") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("a read-only mount cannot be written, a read-write one can", func(t *testing.T) {
		out, code := sh(sb, work, "cat /jm/m1/data.txt && echo x > /jm/m1/new.txt")
		if code == 0 || !strings.Contains(out, "read me") {
			t.Fatalf("writing to the read-only mount succeeded (exit %d): %s", code, out)
		}
		if _, err := os.Stat(filepath.Join(data, "new.txt")); err == nil {
			t.Fatal("a file appeared in the read-only folder on the host")
		}
		if out, code := sh(sb, work, "echo made > made.txt"); code != 0 {
			t.Fatalf("writing to the read-write mount failed: %s", out)
		}
		if b, err := os.ReadFile(filepath.Join(work, "made.txt")); err != nil || strings.TrimSpace(string(b)) != "made" {
			t.Fatalf("the file written in the container is not on the host: %q, %v", b, err)
		}
	})
	t.Run("no network unless switched on", func(t *testing.T) {
		out, code := sh(sb, work, "ls /sys/class/net")
		if code != 0 || !slices.Equal(strings.Fields(out), []string{"lo"}) {
			t.Fatalf("with the network off only the loopback may exist (exit %d): %q", code, out)
		}
		if out, code := sh(sb, work, "nslookup example.com"); code == 0 {
			t.Fatalf("a name lookup worked with the network off: %s", out)
		}
		// The control: the same question with the network on gives a different answer, so the
		// check above is not passing by accident.
		on := sb
		on.Config.Network = true
		if out, code := sh(on, work, "ls /sys/class/net"); code != 0 || len(strings.Fields(out)) < 2 {
			t.Fatalf("with the network on there should be an interface besides the loopback (exit %d): %q", code, out)
		}
	})
	t.Run("the home and the judge's environment are not there", func(t *testing.T) {
		find := "find / \\( -path /proc -o -path /sys \\) -prune -o -name 'jm-*-file' -print; echo ---; env"
		out, code := sh(sb, work, find, "PASSED_IN=yes", "JM_HOME="+home, "JM_SEED=1")
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if !strings.Contains(out, "/jm/m0/jm-work-visible-file") {
			t.Fatalf("the search does not even find the file it should (so it proves nothing): %s", out)
		}
		for _, bad := range []string{"jm-home-secret-file", "JM_HOME", "JM_SEED", "HOST_ONLY_SETTING", "must-not-arrive", "the-judges-home"} {
			if strings.Contains(out, bad) {
				t.Errorf("%q is visible inside the container:\n%s", bad, out)
			}
		}
		if !strings.Contains(out, "PASSED_IN=yes") {
			t.Errorf("a setting that was passed in did not arrive:\n%s", out)
		}
	})
	t.Run("a box can ask the judge and read answers, and cannot change an answer", func(t *testing.T) {
		spool := t.TempDir()
		write(spool, "requests/.keep", "")
		write(spool, "results/earlier.json", "a signed result")
		cmd, err := sb.Container(Spec{Argv: []string{"sh", "-c",
			"echo ask > $JM_SPOOL/requests/new.json && cat $JM_SPOOL/results/earlier.json && echo \"$JM_PATH_MAP\" && " +
				"! rm $JM_SPOOL/results/earlier.json 2>/dev/null && ! sh -c 'echo forged > $JM_SPOOL/results/forged.json' 2>/dev/null"},
			Dir: work, Mounts: []Mount{{Host: work}}, Spool: spool})
		if err != nil {
			t.Fatal(err)
		}
		out, code, _ := execute(t, cmd, 3*time.Minute)
		if code != 0 || !strings.Contains(out, "a signed result") || !strings.Contains(out, `{"/jm/m0":`) {
			t.Fatalf("exit %d: %s", code, out)
		}
		if b, err := os.ReadFile(filepath.Join(spool, "requests", "new.json")); err != nil || strings.TrimSpace(string(b)) != "ask" {
			t.Fatalf("the request written in the box is not in the spool: %q, %v", b, err)
		}
		if b, _ := os.ReadFile(filepath.Join(spool, "results", "earlier.json")); string(b) != "a signed result" {
			t.Fatal("a result was changed or removed from inside the box")
		}
		if _, err := os.Stat(filepath.Join(spool, "results", "forged.json")); err == nil {
			t.Fatal("a result was created from inside the box")
		}
	})
	t.Run("an abandoned command's container is removed", func(t *testing.T) {
		cmd, err := sb.Command(Spec{Argv: []string{"sleep", "300"}, Dir: work, Mounts: mounts})
		if err != nil {
			t.Fatal(err)
		}
		name := cmd.Stop[len(cmd.Stop)-1]
		if _, _, timedOut := execute(t, cmd, 10*time.Second); !timedOut {
			t.Fatal("sleep 300 ended by itself")
		}
		cmd.Kill()
		if out, err := exec.Command(engine, "inspect", name).CombinedOutput(); err == nil {
			t.Fatalf("container %s still exists after Kill: %s", name, out)
		}
	})
}

func TestWarmImagePlan(t *testing.T) {
	sb := Sandbox{Home: t.TempDir(), Config: Config{Mode: ModeContainer, Engine: "docker"}, LookPath: func(n string) (string, error) { return "/usr/bin/" + n, nil }}
	w, err := sb.WarmImage("golang:1.24", []string{"go install example.com/tool@v1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(w.Dockerfile, "FROM golang:1.24\nRUN ") || !strings.Contains(w.Dockerfile, "go build std") || !strings.HasSuffix(w.Dockerfile, "RUN go install example.com/tool@v1\n") {
		t.Fatalf("%q", w.Dockerfile)
	}
	if !strings.HasPrefix(w.Tag, "jm-judge:") || strings.Join(w.Argv[1:], " ") != "build -t "+w.Tag+" -" {
		t.Fatalf("%+v", w)
	}
	again, _ := sb.WarmImage("golang:1.24", []string{"go install example.com/tool@v1"})
	other, _ := sb.WarmImage("golang:1.23", nil)
	if again.Tag != w.Tag || other.Tag == w.Tag {
		t.Fatal("the tag must identify the recipe: same recipe, same tag; different recipe, different tag")
	}
	for _, bad := range [][]string{{"echo a\nCOPY / /stolen"}, {"  "}} {
		if _, err := sb.WarmImage("golang:1.24", bad); err == nil {
			t.Errorf("%q must be refused: one command per line, nothing smuggled into the recipe", bad)
		}
	}
	if _, err := sb.WarmImage("bad image!", nil); err == nil {
		t.Error("an invalid image name must be refused")
	}
}
