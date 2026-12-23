package advise

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A hardware suggestion that names a setting can be judged without anyone editing anything: the
// lab runs the program with the setting and without it and times both. That is what makes those
// suggestions cheap, and it is also what makes them dangerous. The setting comes from a model, or
// from a file the model read, and several perfectly ordinary variables run code: LD_PRELOAD loads
// a library into every process, NODE_OPTIONS=--require and PYTHONSTARTUP run a script, GOFLAGS
// can carry -toolexec, RUSTC_WRAPPER and JAVA_TOOL_OPTIONS name programs to start. So advice may
// only carry settings from the short list below, and only with values of the one shape each is
// meant to have: a count, a percentage, a size. Everything else is dropped from the suggestion and
// said to have been dropped. An operator who wants to try some other setting still can, by typing
// it: jm lab try NAME -label L -env K=V.

type knob struct {
	name string
	what string
	ok   func(v string) bool
}

func count(lo, hi int) func(string) bool {
	return func(v string) bool {
		if len(v) == 0 || len(v) > 4 || v[0] == '+' || v[0] == '-' {
			return false
		}
		n, err := strconv.Atoi(v)
		return err == nil && n >= lo && n <= hi
	}
}

var (
	reMakeJobs = regexp.MustCompile(`^-j([0-9]{1,3})$`)
	reGoJobs   = regexp.MustCompile(`^-p=([0-9]{1,3})$`)
	reMemLimit = regexp.MustCompile(`^([0-9]{1,7})(MiB|GiB)$`)
	reNodeHeap = regexp.MustCompile(`^--max-old-space-size=([0-9]{2,6})$`)
)

func atLeastOne(re *regexp.Regexp) func(string) bool {
	return func(v string) bool {
		m := re.FindStringSubmatch(v)
		if m == nil {
			return false
		}
		n, err := strconv.Atoi(m[1])
		return err == nil && n >= 1
	}
}

var knobs = []knob{
	{"GOMAXPROCS", "threads the Go runtime runs Go code on", count(1, 1024)},
	{"GOFLAGS", "only -p=N: how many packages the go command builds or tests at once", atLeastOne(reGoJobs)},
	{"GOGC", "how much the Go heap may grow before a collection, in percent (default 100)", count(10, 1000)},
	{"GOMEMLIMIT", "a soft cap on the Go runtime's memory, as <N>MiB or <N>GiB", func(v string) bool {
		m := reMemLimit.FindStringSubmatch(v)
		if m == nil {
			return false
		}
		n, _ := strconv.Atoi(m[1])
		return m[2] == "GiB" && n >= 1 || n >= 64 // below this a Go program spends its time collecting
	}},
	{"CARGO_BUILD_JOBS", "how many crates cargo compiles at once", count(1, 1024)},
	{"RAYON_NUM_THREADS", "threads in a Rust program's rayon pool", count(1, 1024)},
	{"TOKIO_WORKER_THREADS", "worker threads of a Rust program's tokio runtime", count(1, 1024)},
	{"MAKEFLAGS", "only -jN: how many recipes make runs at once (make's own default is 1)", atLeastOne(reMakeJobs)},
	{"CMAKE_BUILD_PARALLEL_LEVEL", "how many jobs cmake --build starts", count(1, 1024)},
	{"OMP_NUM_THREADS", "threads of OpenMP code (C, C++, Fortran, and the numeric libraries built on it)", count(1, 1024)},
	{"OPENBLAS_NUM_THREADS", "threads of OpenBLAS (under NumPy and others)", count(1, 1024)},
	{"MKL_NUM_THREADS", "threads of Intel MKL (under NumPy and others)", count(1, 1024)},
	{"NUMEXPR_NUM_THREADS", "threads of numexpr (under pandas)", count(1, 1024)},
	{"VECLIB_MAXIMUM_THREADS", "threads of Apple's Accelerate", count(1, 1024)},
	{"UV_THREADPOOL_SIZE", "threads Node.js uses for file, DNS and crypto work (default 4)", count(1, 1024)},
	{"NODE_OPTIONS", "only --max-old-space-size=N: the Node.js heap limit in MB", atLeastOne(reNodeHeap)},
	{"JULIA_NUM_THREADS", "threads of a Julia program", count(1, 1024)},
	{"MALLOC_ARENA_MAX", "how many separate heaps glibc's allocator keeps (fewer = less memory, more contention)", count(1, 64)},
}

// Knob describes one setting advice may carry, for the context an agent is given.
type Knob struct {
	Name string `json:"name"`
	What string `json:"what"`
}

// Knobs lists the settings advice may carry.
func Knobs() []Knob {
	out := make([]Knob, len(knobs))
	for i, k := range knobs {
		out[i] = Knob{k.name, k.what}
	}
	return out
}

// CheckEnv says why a list of KEY=VALUE settings may not be carried by advice, or returns "" when
// all of it may. Names are matched exactly: a setting's name in another case is another variable
// on most systems, and on the one where it is not it gains nothing by being accepted.
func CheckEnv(env []string) string {
	seen := map[string]bool{}
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Sprintf("%q is not KEY=VALUE", clip(kv, 40))
		}
		i := slices.IndexFunc(knobs, func(k knob) bool { return k.name == name })
		if i < 0 {
			return fmt.Sprintf("%s is not one of the settings advice may carry", clip(name, 40))
		}
		if !knobs[i].ok(value) {
			return fmt.Sprintf("%s=%s is not a value of the plain shape that setting takes", name, clip(value, 40))
		}
		if seen[name] {
			return name + " is set twice"
		}
		seen[name] = true
	}
	return ""
}

// envKey identifies a set of settings whatever order it was written in.
func envKey(env []string) string {
	s := slices.Clone(env)
	slices.Sort(s)
	return strings.Join(s, "\n")
}

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Label names the lab experiment for a set of settings. The same settings always get the same
// label, so a suggestion that returns in later advice is recognised as already judged.
func Label(env []string) string {
	s := slices.Clone(env)
	slices.Sort(s)
	slug := strings.Trim(reSlug.ReplaceAllString(strings.ToLower(strings.Join(s, "-")), "-"), "-")
	if len(slug) <= 44 {
		return "adv-" + slug
	}
	sum := sha256.Sum256([]byte(envKey(env)))
	return fmt.Sprintf("adv-%d-settings-%s", len(env), hex.EncodeToString(sum[:4]))
}

// stack is what a target is made of, as far as it shows from outside: the tool its workload
// starts and the files in its tree. It decides which settings are worth an experiment and which
// profiler to name.
type stack struct {
	tool                           string // the workload's program, lower case, without path or .exe
	goTool, cargo, make, cmake     bool   // the workload itself is this build tool
	golang, rust, python, node, cc bool   // the tree holds this language
}

func stackOf(run []string, s Survey) stack {
	st := stack{tool: toolOf(run)}
	switch st.tool {
	case "go":
		st.goTool, st.golang = true, true
	case "cargo":
		st.cargo, st.rust = true, true
	case "make", "gmake", "mingw32-make":
		st.make = true
	case "cmake", "ctest":
		st.cmake = true
	case "python", "python3", "py", "pytest", "uv", "poetry", "pipenv", "tox":
		st.python = true
	case "node", "npm", "npx", "pnpm", "yarn", "bun", "deno":
		st.node = true
	}
	has := func(names ...string) bool {
		return slices.ContainsFunc(s.BuildFiles, func(f string) bool {
			return slices.Contains(names, strings.ToLower(f[strings.LastIndex(f, "/")+1:]))
		})
	}
	lang := func(name string) bool {
		return slices.ContainsFunc(s.Languages, func(c Count) bool { return c.Name == name })
	}
	st.golang = st.golang || has("go.mod") || lang("Go")
	st.rust = st.rust || has("cargo.toml") || lang("Rust")
	st.python = st.python || has("pyproject.toml", "requirements.txt", "setup.py") || lang("Python")
	st.node = st.node || has("package.json") || lang("JavaScript") || lang("TypeScript")
	st.cc = lang("C") || lang("C++") || lang("Fortran")
	return st
}

// toolOf names the program a workload really runs. A workload is often started through something
// else (sh -c "...", env K=V ..., jm exec -- ...): then it is the first word after the wrapper
// that is not a flag, a setting or a number.
func toolOf(run []string) string {
	base := func(arg string) string {
		return strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(arg, `\`, "/"))), ".exe")
	}
	name := func(arg string) string {
		arg = strings.TrimSpace(arg)
		if strings.HasSuffix(strings.ToLower(arg), ".exe") {
			return base(arg) // a path to a program, spaces and all (C:\Program Files\...)
		}
		arg, _, _ = strings.Cut(arg, " ") // sh -c carries a whole command in one argument
		return base(arg)
	}
	if len(run) == 0 {
		return ""
	}
	first := name(run[0])
	if strings.ContainsAny(run[0], `/\`) {
		first = base(strings.TrimSpace(run[0])) // the program itself is one path, whatever spaces it holds
	}
	if !wrappers[first] {
		return first
	}
	rest := run[1:]
	if i := slices.Index(rest, "--"); i >= 0 {
		rest = rest[i+1:]
	}
	for _, arg := range rest {
		word, _, _ := strings.Cut(strings.TrimSpace(arg), " ")
		_, numErr := strconv.Atoi(word)
		switch {
		case word == "", numErr == nil, strings.HasPrefix(word, "-"), strings.Contains(word, "="):
		case len(word) <= 3 && strings.HasPrefix(word, "/"): // cmd /c
		case wrappers[name(arg)]:
		default:
			return name(arg)
		}
	}
	return first
}

var wrappers = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "cmd": true, "powershell": true, "pwsh": true,
	"env": true, "time": true, "nice": true, "ionice": true, "timeout": true, "jm": true, "exec": true, "run": true,
}

// family is one way of telling a program how many workers to use: usually a single setting,
// sometimes several that only make sense together.
type family struct {
	name string
	set  func(n int) []string
}

func one(name string) func(int) []string {
	return func(n int) []string { return []string{name + "=" + strconv.Itoa(n)} }
}

// workerKnobs lists the worker-count settings that could apply to this target, the likeliest
// first: the workload's own tool before what its tree merely contains.
func workerKnobs(st stack) []family {
	var out []family
	add := func(when bool, name string, set func(int) []string) {
		if when && !slices.ContainsFunc(out, func(f family) bool { return f.name == name }) {
			out = append(out, family{name, set})
		}
	}
	add(st.goTool, "the go command's parallel packages", func(n int) []string { return []string{"GOFLAGS=-p=" + strconv.Itoa(n)} })
	add(st.cargo, "cargo's parallel crates", one("CARGO_BUILD_JOBS"))
	add(st.make, "make's parallel recipes", func(n int) []string { return []string{"MAKEFLAGS=-j" + strconv.Itoa(n)} })
	add(st.cmake, "cmake's parallel jobs", one("CMAKE_BUILD_PARALLEL_LEVEL"))
	add(st.golang, "the Go runtime's threads", one("GOMAXPROCS"))
	add(st.rust && !st.cargo, "the rayon pool", one("RAYON_NUM_THREADS"))
	add(st.rust && !st.cargo, "the tokio runtime's workers", one("TOKIO_WORKER_THREADS"))
	add(st.python, "the numeric libraries' threads", func(n int) []string {
		v := strconv.Itoa(n)
		return []string{"OMP_NUM_THREADS=" + v, "OPENBLAS_NUM_THREADS=" + v, "MKL_NUM_THREADS=" + v, "NUMEXPR_NUM_THREADS=" + v}
	})
	add(st.cc && !st.python, "OpenMP's threads", one("OMP_NUM_THREADS"))
	add(st.node, "Node's thread pool", one("UV_THREADPOOL_SIZE"))
	return out
}

// jobKnobs lists the settings that make a build tool start more jobs at once. Only tools whose
// own default is one job, or depends on how they were configured, are here: go and cargo already
// use every core unless told otherwise.
func jobKnobs(st stack) []family {
	var out []family
	if st.make {
		out = append(out, family{"make's parallel recipes", func(n int) []string { return []string{"MAKEFLAGS=-j" + strconv.Itoa(n)} }})
	}
	if st.cmake {
		out = append(out, family{"cmake's parallel jobs", one("CMAKE_BUILD_PARALLEL_LEVEL")})
	}
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 { // not inside a character
		n--
	}
	return s[:n] + "..."
}
