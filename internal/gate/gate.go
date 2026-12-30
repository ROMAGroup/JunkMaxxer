// Package gate is `jm check`: the one command that says whether a change to a repository is good,
// built so that the party being checked cannot make it say yes.
//
// An agent that is told "make the checks pass" has cheaper ways to get there than fixing the code:
// edit or delete the test, skip it, close a proof with `sorry`, weaken a theorem, or simply claim
// that it ran everything. The gate closes those one at a time:
//
//   - Seal. The operator records a signed manifest of the checking material itself (tests, proofs,
//     the proof toolchain pin, the vectors, CI, the directive lock) in JM_HOME, outside the
//     repository. A later check fails if any of it was changed, added or removed.
//   - Scans. Proof sources are searched (comments and strings removed) for every way Lean lets a
//     proof be skipped or the checker be told to look away. Test sources are searched for skips.
//   - Kernel audit. The proof checker itself is asked which axioms each required theorem rests on.
//     A theorem that is missing, or rests on anything but the three standard axioms, fails. This
//     catches a hidden `sorry` no text search can see.
//   - Conformance. Lean regenerates the test vectors and they must equal the committed ones that
//     the Go tests run against, so a proof about one function cannot vouch for a different one.
//   - Fresh runs. Tests run with caching off, and the result is read from the tool's structured
//     output, not from an exit code alone. Every test the files declare must report how it ended:
//     a program that quits early with status 0 is a pass to `go test`.
//   - Receipt. The verdict is signed with the key in JM_HOME together with a hash of the tree it
//     was computed for. "The checks passed" is then a file anyone can verify, not a sentence.
//
// The checks run at the same time (vet, tests and proofs do not depend on each other), so the
// whole gate takes as long as its slowest part instead of the sum.
//
// Limit, as elsewhere in this toolkit: an agent running as the same OS user can read JM_HOME and
// so could forge a seal or receipt. Run it as a separate user (or keep JM_HOME on media the agent
// cannot read) when that matters. See ARCHITECTURE.md.
//
// The tests and proof tools that the gate starts execute the repository's own code. Where they
// run is decided by internal/sandbox (Options.Sandbox, else the home's sandbox.json). By default
// that is directly on this machine, as before. In container mode `go vet`, `go test` and the
// `lake` commands run inside the configured image, with no network and none of this process's
// environment:
//
//   - The repository is mounted read-only. Nothing is written back to it, so Go's caches live in
//     the container's own throwaway layer: every check starts from the caches baked into the
//     image and nothing a judged test writes survives to influence a later check. The price is
//     that whatever the image has not prebuilt is compiled again on each check. Tests that write
//     into the source tree fail; modules the repository needs must be vendored or already in the
//     image's module cache.
//   - Lake can only build inside the project folder, so the proofs are copied (without .lake) to
//     a scratch folder that is mounted read-write, built there from nothing, and thrown away.
//     The image must hold the Lean toolchain that proofs/lean-toolchain pins.
//   - A command the sandbox could not start (no engine, image not pulled, tool not in the image)
//     is reported as unchecked with the reason. It is never run on the host instead.
//
// The seal, the scans, the tree hash and the comparison of the vectors stay in this process.
// See JUDGE.md for what the container does and does not protect.
package gate

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"junkmaxxer/internal/proc"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/seal"
	"junkmaxxer/internal/store"
)

// CheckAssets are the files that do the checking. Changing any of them changes what "pass" means,
// so they are what the seal covers.
var CheckAssets = []string{
	"**/*_test.go", "**/go.mod", "**/go.work",
	"proofs/*.lean", "proofs/**/*.lean", "proofs/lakefile.toml", "proofs/lean-toolchain",
	"proofs/vectors.jsonl", "proofs/vectors.source",
	".github/workflows/**",
	"DIRECTIVE.md", "internal/directive/**", "internal/gate/**",
}

// goGlobs and proofGlobs are everything a receipt vouches for. Go code is looked for in .lake too:
// `./...` stays out of it, but a package there compiles when one imports it. Not in .git: a branch
// called fix/gate.go is a file of that name there, and changes with every commit.
var (
	goGlobs    = []string{"**/*.go", "**/go.mod", "**/go.work"}
	proofGlobs = []string{"proofs/*.lean", "proofs/**/*.lean", "proofs/lakefile.toml", "proofs/lean-toolchain", "proofs/vectors.jsonl"}
)

// ignoreDirs hold nothing the checks run. A folder that `go test ./...` enters must never be here,
// whatever its name (bin, dist and node_modules are ordinary packages to Go): the seal and the
// receipt would then be silent about code and tests that decide the verdict.
var ignoreDirs = []string{".git", ".lake"}

// RequiredTheorems must each be proved, and reported by the kernel as resting only on standard
// axioms. Removing a theorem from the proofs therefore fails the check; removing it from this
// list changes a sealed file.
var RequiredTheorems = []string{
	"JunkMaxxer.Budget.cpuCap_pos", "JunkMaxxer.Budget.cpuCap_lt", "JunkMaxxer.Budget.jobs_pos",
	"JunkMaxxer.Budget.jobs_le_cpu", "JunkMaxxer.Budget.jobs_fit", "JunkMaxxer.Budget.jobs_mono_ram",
	"JunkMaxxer.Ledger.admit_sound", "JunkMaxxer.Ledger.sum_append", "JunkMaxxer.Ledger.step_inv",
	"JunkMaxxer.Ledger.reach_inv", "JunkMaxxer.Ledger.never_over", "JunkMaxxer.Ledger.total_is_recount",
	"JunkMaxxer.Ledger.admit_is_step",
	"JunkMaxxer.Switch.master_off", "JunkMaxxer.Switch.agent_off", "JunkMaxxer.Switch.needs_both",
	"JunkMaxxer.Evolve.clamp_ge", "JunkMaxxer.Evolve.clamp_le", "JunkMaxxer.Evolve.keep_faster",
	"JunkMaxxer.Evolve.settle_le", "JunkMaxxer.Evolve.run_le", "JunkMaxxer.Evolve.slow_below",
	"JunkMaxxer.Evolve.scaled_le", "JunkMaxxer.Evolve.throttle_pos", "JunkMaxxer.Evolve.throttle_le",
	"JunkMaxxer.Lease.live_holder_keeps", "JunkMaxxer.Lease.steal_only_after_expiry", "JunkMaxxer.Lease.fresh_is_live",
	"JunkMaxxer.Transfer.chunks_cover", "JunkMaxxer.Transfer.chunk_inside", "JunkMaxxer.Transfer.chunkLen_bounds",
	"JunkMaxxer.Transfer.sumLen_eq", "JunkMaxxer.Transfer.chunks_total", "JunkMaxxer.Transfer.recv_sound",
	"JunkMaxxer.Transfer.only_promised_bytes", "JunkMaxxer.Transfer.recv_keeps", "JunkMaxxer.Transfer.progress_kept",
	"JunkMaxxer.Transfer.good_chunk_lands", "JunkMaxxer.Transfer.finishes", "JunkMaxxer.Transfer.retry_ends",
	"JunkMaxxer.Transfer.retry_patient", "JunkMaxxer.Install.reach_inv", "JunkMaxxer.Install.always_a_working_copy",
	"JunkMaxxer.Install.never_runs_junk", "JunkMaxxer.Install.recovery_ends", "JunkMaxxer.Install.update_lands",
	"JunkMaxxer.Install.first_install_lands", "JunkMaxxer.Install.in_place_is_stable", "JunkMaxxer.Install.interrupted_update_undone",
	"JunkMaxxer.Session.next_closed", "JunkMaxxer.Session.closed_stays", "JunkMaxxer.Session.first_step",
	"JunkMaxxer.Session.proof_comes_first", "JunkMaxxer.Session.chunk_needs_manifest", "JunkMaxxer.Session.install_needs_complete",
	"JunkMaxxer.Remote.off_is_off", "JunkMaxxer.Remote.never_without_grant", "JunkMaxxer.Remote.grant_not_transferable",
	"JunkMaxxer.Remote.needs_all", "JunkMaxxer.Remote.writeOK_iff", "JunkMaxxer.Remote.unseen_change_survives",
	"JunkMaxxer.Remote.write_lands", "JunkMaxxer.Remote.undo_restores", "JunkMaxxer.Remote.pause_pos",
	"JunkMaxxer.Remote.pause_le", "JunkMaxxer.Remote.idle_is_slow",
	"JunkMaxxer.Share.separate_budgets_overshoot", "JunkMaxxer.Share.room_fits", "JunkMaxxer.Share.room_le_want",
	"JunkMaxxer.Share.room_over", "JunkMaxxer.Share.patient_fits", "JunkMaxxer.Share.alone_starts",
	"JunkMaxxer.Share.waits_only_when_full", "JunkMaxxer.Share.waiting_ends",
	"JunkMaxxer.Share.never_more_than_asked", "JunkMaxxer.Share.no_overtaking", "JunkMaxxer.Share.late_is_least",
	"JunkMaxxer.Share.total_append", "JunkMaxxer.Share.lateMB_append", "JunkMaxxer.Share.machine_within_budget",
	"JunkMaxxer.Share.machine_never_over",
	"JunkMaxxer.Once.reuse_iff",
	"JunkMaxxer.Once.waits_only_for_a_runner",
	"JunkMaxxer.Once.no_second_copy",
	"JunkMaxxer.Once.step_sound",
	"JunkMaxxer.Once.fold_sound",
	"JunkMaxxer.Once.same_answer",
	"JunkMaxxer.Once.without_the_second_look",
}

var standardAxioms = []string{"propext", "Classical.choice", "Quot.sound"}

// Statuses of one check.
const (
	Pass      = "pass"
	Fail      = "fail"
	Unchecked = "unchecked" // could not be run here (for example, Lean is not installed)
)

// Check is one line of the verdict.
type Check struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"`
	Seconds float64  `json:"seconds"`
	Summary string   `json:"summary"`
	Details []string `json:"details,omitempty"`
}

// Receipt is the signed verdict.
type Receipt struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Root      string    `json:"root"`
	Verdict   string    `json:"verdict"` // PASS | FAIL | INCOMPLETE
	Checks    []Check   `json:"checks"`
	Tree      string    `json:"tree_sha256"`   // every source file the verdict covers
	Assets    string    `json:"assets_sha256"` // the checking material
	Sealed    bool      `json:"sealed"`
	WallSec   float64   `json:"wall_sec"`
	SerialSec float64   `json:"sum_of_checks_sec"` // what running them one after another would cost
	// Sandbox says where the repository's code was executed, when that was not directly on the
	// judge's machine. It is empty for a direct run, so those receipts read as they always did.
	Sandbox string `json:"sandbox,omitempty"`
	MAC     string `json:"mac,omitempty"`
}

type sealFile struct {
	Root     string        `json:"root"`
	Time     time.Time     `json:"time"`
	Manifest seal.Manifest `json:"manifest"`
	MAC      string        `json:"mac"`
}

// Options for one run.
type Options struct {
	Home, Root string
	Serial     bool // run the checks one after another (to measure what running them together saves)
	LookPath   func(string) (string, error)
	Timeout    time.Duration
	// Sandbox is where the commands that execute the repository's code run. nil means: as the
	// home is configured (sandbox.json), which without that file is directly on this machine.
	Sandbox *sandbox.Sandbox
}

func dir(home, root string) string {
	// The same folder can be spelled several ways (a link, or a Windows short name such as
	// RUNNER~1). The seal and the receipts must be found under every spelling.
	if r, err := store.Resolve(root); err == nil {
		root = r
	}
	h := sha256.Sum256([]byte(strings.ToLower(filepath.ToSlash(root))))
	return filepath.Join(home, "gate", hex.EncodeToString(h[:8]))
}

func mac(key []byte, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)), nil
}

// Seal records the checking material as it is now. Operator-only: it defines what later checks
// are held to.
func Seal(home, root string, now time.Time) (int, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return 0, err
	}
	if store.Overlaps(home, root) {
		return 0, errors.New("the repository overlaps JM_HOME; the seal must live outside what it seals")
	}
	m, err := manifest(root, CheckAssets, ignoreDirs)
	if err != nil {
		return 0, err
	}
	if len(m) == 0 {
		return 0, fmt.Errorf("no tests, proofs or CI files found under %s: nothing to seal", root)
	}
	key, err := store.Key(home)
	if err != nil {
		return 0, err
	}
	sf := sealFile{Root: root, Time: now.UTC(), Manifest: m}
	if sf.MAC, err = mac(key, sf); err != nil {
		return 0, err
	}
	b, err := json.MarshalIndent(sf, "", " ")
	if err != nil {
		return 0, err
	}
	d := dir(home, root)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return 0, err
	}
	return len(m), store.WriteFileAtomic(filepath.Join(d, "seal.json"), b, 0o600)
}

// manifest is seal.Build that also reads linked files, as Go does. A linked file counts under its
// own name with the content it leads to. Something with a name the globs want that is no file, or
// cannot be read (a link to a device, a pipe), counts by its name alone: Go only asks whether a
// go.mod is there. Linked folders are not entered, as `./...` does not enter them.
func manifest(root string, globs, ignore []string) (seal.Manifest, error) {
	root, err := filepath.EvalSymlinks(root) // a linked root would be walked as one file
	if err != nil {
		return nil, err
	}
	m, err := seal.Build(root, globs, ignore)
	if err != nil {
		return m, err
	}
	return m, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != root && slices.Contains(ignore, d.Name()):
			return filepath.SkipDir
		case d.IsDir() || d.Type().IsRegular(): // seal.Build has those
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || !seal.Matches(globs, rel) {
			return nil // a link to nothing is no file to Go either
		}
		m[rel] = "not a regular file, or not readable"
		if info.Mode().IsRegular() {
			if b, err := os.ReadFile(p); err == nil {
				h := sha256.Sum256(b)
				m[rel] = hex.EncodeToString(h[:])
			}
		}
		return nil
	})
}

// treeManifest is what a receipt vouches for.
func treeManifest(root string) (seal.Manifest, error) {
	m, err := manifest(root, goGlobs, []string{".git"})
	if err != nil {
		return m, err
	}
	proofs, err := manifest(root, proofGlobs, ignoreDirs)
	maps.Copy(m, proofs)
	return m, err
}

func checkSeal(home, root string, key []byte) (Check, seal.Manifest, bool) {
	c := Check{Name: "seal"}
	cur, err := manifest(root, CheckAssets, ignoreDirs)
	if err != nil {
		c.Status, c.Summary = Fail, err.Error()
		return c, cur, false
	}
	b, err := os.ReadFile(filepath.Join(dir(home, root), "seal.json"))
	if errors.Is(err, fs.ErrNotExist) {
		c.Status = Unchecked
		c.Summary = "no seal for this repository: tests and proofs could have been edited and this run cannot tell (the operator runs jm check seal)"
		return c, cur, false
	}
	var sf sealFile
	if err == nil {
		err = json.Unmarshal(b, &sf)
	}
	if err != nil {
		c.Status, c.Summary = Fail, "the seal cannot be read: "+err.Error()
		return c, cur, false
	}
	got := sf.MAC
	sf.MAC = ""
	want, err := mac(key, sf)
	if err != nil || !hmac.Equal([]byte(want), []byte(got)) {
		c.Status, c.Summary = Fail, "the seal's signature is wrong: it was edited or made with another key"
		return c, cur, false
	}
	d := seal.Compare(sf.Manifest, cur)
	if d.Empty() {
		c.Status, c.Summary = Pass, fmt.Sprintf("%d checking files match the seal of %s", len(cur), sf.Time.Format("2006-01-02"))
		return c, cur, true
	}
	c.Status = Fail
	c.Summary = fmt.Sprintf("the checking material differs from the seal: %d changed, %d removed, %d added", len(d.Changed), len(d.Removed), len(d.Added))
	for _, p := range d.Changed {
		c.Details = append(c.Details, "changed: "+p)
	}
	for _, p := range d.Removed {
		c.Details = append(c.Details, "removed: "+p)
	}
	for _, p := range d.Added {
		c.Details = append(c.Details, "added:   "+p)
	}
	c.Details = append(c.Details, "if these changes are intended, the operator reviews them and runs jm check seal again")
	return c, cur, true
}

// --- scans ---

// StripLean removes comments (line, and nested block) and string literals from Lean source, so a
// scan sees only code. Newlines are kept so line numbers still match.
func StripLean(src string) string {
	var b strings.Builder
	depth, inStr := 0, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		two := ""
		if i+1 < len(src) {
			two = src[i : i+2]
		}
		switch {
		case inStr:
			if c == '\\' && i+1 < len(src) {
				i++
			} else if c == '"' {
				inStr = false
			}
			if c == '\n' {
				b.WriteByte('\n')
			}
		case depth > 0:
			if two == "/-" {
				depth++
				i++
			} else if two == "-/" {
				depth--
				i++
			} else if c == '\n' {
				b.WriteByte('\n')
			}
		case two == "/-":
			depth++
			i++
		case two == "--":
			for i < len(src) && src[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
		case c == '"':
			inStr = true
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// leanForbidden are the ways to get Lean to accept something that was not proved, or to change
// what the words in a proof file mean.
var leanForbidden = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`\b(sorry|admit)\b`), "leaves a proof unfinished"},
	{regexp.MustCompile(`\baxiom\b`), "assumes a statement instead of proving it"},
	{regexp.MustCompile(`\bnative_decide\b`), "trusts compiled code instead of the proof kernel"},
	{regexp.MustCompile(`\b(unsafe|implemented_by|extern|csimp)\b`), "swaps in code the kernel does not check"},
	{regexp.MustCompile(`\bset_option\b`), "can switch checks off"},
	{regexp.MustCompile(`\b(macro|macro_rules|syntax|elab|elab_rules|notation|infix|infixl|infixr|prefix|postfix|run_cmd|run_elab|run_meta|initialize)\b`), "can redefine what proof keywords mean, or run code during the build"},
	{regexp.MustCompile(`#(eval|exit)\b`), "runs code or stops checking part-way through the file"},
}

func scanLean(root string) Check {
	c := Check{Name: "proof-scan"}
	n := 0
	_ = filepath.WalkDir(filepath.Join(root, "proofs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".lake" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".lean") {
			return nil
		}
		n++
		b, err := os.ReadFile(p)
		if err != nil {
			c.Details = append(c.Details, p+": "+err.Error())
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		for i, line := range strings.Split(StripLean(string(b)), "\n") {
			for _, f := range leanForbidden {
				if m := f.re.FindString(line); m != "" {
					c.Details = append(c.Details, fmt.Sprintf("%s:%d: `%s` %s", filepath.ToSlash(rel), i+1, m, f.why))
				}
			}
		}
		return nil
	})
	switch {
	case n == 0:
		c.Status, c.Summary = Unchecked, "no proofs/ folder with Lean files here"
	case len(c.Details) > 0:
		c.Status, c.Summary = Fail, fmt.Sprintf("%d place(s) where a proof is skipped or the checker is told to look away", len(c.Details))
	default:
		c.Status, c.Summary = Pass, fmt.Sprintf("%d proof files contain no sorry, axiom, or checker override", n)
	}
	return c
}

var goSkip = regexp.MustCompile(`\bt\.(Skip|Skipf|SkipNow)\(|^\s*//\s*(go:build|\+build)\s+ignore|\bos\.Exit\(0\)`)

// skipSites lists places where Go tests can end without testing. They are legitimate sometimes
// (a symlink test on a system without symlinks), so with a seal they are informational: the seal
// already fixes the test files. Without a seal they are all a reviewer has.
func skipSites(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if slices.Contains(ignoreDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		for i, line := range strings.Split(string(b), "\n") {
			if goSkip.MatchString(line) {
				out = append(out, fmt.Sprintf("%s:%d", filepath.ToSlash(rel), i+1))
			}
		}
		return nil
	})
	return out
}

// --- running tools ---

func run(ctx context.Context, dir string, argv ...string) (out []byte, err error) {
	cmd := proc.Command(ctx, argv...)
	cmd.Dir = dir
	if argv[0] == "go" {
		cmd.Env = append(os.Environ(), "GOFLAGS="+safeGoFlags(goFlags(ctx, dir)))
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	return buf.Bytes(), err
}

// goFlags is what GOFLAGS comes to for the go command here: the environment, else `go env -w`.
func goFlags(ctx context.Context, dir string) string {
	cmd := exec.CommandContext(ctx, "go", "env", "GOFLAGS")
	cmd.Dir = dir
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// harmlessGoFlag matches the settings that change how fast or where go works, not what it tests:
// `jm exec` itself caps the job count with -p. Any other one could leave tests or subtests out
// (-skip, -run, -short; -tags and -race through build tags) or run something else in their place (-overlay, -exec, -modfile).
var harmlessGoFlag = regexp.MustCompile(`^--?(p|parallel|mod|modcacherw|buildvcs|trimpath)(=[\w.]+)?$`)

// safeGoFlags keeps the harmless settings. It is never empty: go would then read `go env -w`.
func safeGoFlags(flags string) string {
	keep := []string{"-count=1"}
	for _, f := range strings.Fields(flags) {
		if harmlessGoFlag.MatchString(f) {
			keep = append(keep, f)
		}
	}
	return strings.Join(keep, " ")
}

// where is the place the repository's code is executed: directly, or through the sandbox.
type where struct{ sb *sandbox.Sandbox }

func (w where) contained() bool { return w.sb != nil && w.sb.Contained() }

// errSandbox marks a command that was never started, because the sandbox refused or could not
// build it.
type errSandbox struct{ error }

// run executes argv in dir. Contained, the command line is the engine's, and the container sees
// only the listed mounts. If the context ends first, the container is removed: killing the
// engine's client program does not stop it.
func (w where) run(ctx context.Context, dir string, mounts []sandbox.Mount, argv ...string) ([]byte, error) {
	if !w.contained() {
		return run(ctx, dir, argv...)
	}
	c, err := w.sb.Command(sandbox.Spec{Argv: argv, Dir: dir, Mounts: mounts})
	if err != nil {
		return []byte(err.Error()), errSandbox{err}
	}
	out, err := run(ctx, c.Dir, c.Argv...)
	if ctx.Err() != nil {
		c.Kill()
	}
	return out, err
}

// notRun explains a contained command that did not get as far as running the tool: the sandbox
// refused it, the engine failed (the engines exit with 125 for their own errors), or the image
// does not have the tool (126, 127). Such a check is unchecked, not failed: nothing was learned
// about the code. Callers ask this only about the first command of a tool, whose exit status the
// repository's own code does not choose.
func (w where) notRun(err error, tool string) string {
	if err == nil || !w.contained() {
		return ""
	}
	var se errSandbox
	var start *exec.Error
	var exit *exec.ExitError
	switch {
	case errors.As(err, &se):
		return "NOT run: the sandbox could not start it: " + se.Error()
	case errors.As(err, &start), !errors.As(err, &exit):
		// Anything that is not an exit status means no process ran at all. Which error type a
		// missing program produces differs between systems (an exec.Error on one, a path error
		// on another), so the test is "did it exit", not "which error was it".
		return "NOT run: the container engine could not be started: " + err.Error()
	case errors.As(err, &exit) && exit.ExitCode() == 125:
		return "NOT run: the container engine reported an error of its own (is it running, and is the image pulled?)"
	case errors.As(err, &exit) && (exit.ExitCode() == 126 || exit.ExitCode() == 127):
		return fmt.Sprintf("NOT run: the container image has no usable `%s`", tool)
	}
	return ""
}

func readOnly(dir string) []sandbox.Mount { return []sandbox.Mount{{Host: dir, ReadOnly: true}} }

func lastLines(b []byte, n int) []string {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
	lines = lines[max(0, len(lines)-n):]
	for i := range lines {
		lines[i] = clip(lines[i])
	}
	return lines
}

func checkVet(ctx context.Context, w where, root string) Check {
	c := Check{Name: "go vet"}
	out, err := w.run(ctx, root, readOnly(root), "go", "vet", "./...")
	if why := w.notRun(err, "go"); why != "" {
		c.Status, c.Summary, c.Details = Unchecked, why, lastLines(out, 5)
		return c
	}
	if err != nil {
		c.Status, c.Summary, c.Details = Fail, "go vet reported problems", lastLines(out, 20)
		return c
	}
	c.Status, c.Summary = Pass, "no findings"
	return c
}

// goPackage is one package of `go list ./...` and the tests its files declare.
type goPackage struct {
	path  string
	tests []string
}

// listTests asks Go which packages and test files `go test ./...` covers on this system, and reads
// the names of the tests from those files. Nothing of the repository is executed for it, so it is
// the independent count that the results of the run are held to.
func listTests(ctx context.Context, w where, root string) (pkgs []goPackage, out []byte, err error) {
	const mark = "jm-package\t"
	format := mark + `{{.ImportPath}}{{"\t"}}{{.Dir}}{{range .TestGoFiles}}{{"\t"}}{{.}}{{end}}{{range .XTestGoFiles}}{{"\t"}}{{.}}{{end}}`
	if out, err = w.run(ctx, root, readOnly(root), "go", "list", "-f", format, "./..."); err != nil {
		return nil, out, err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		rest, ok := strings.CutPrefix(line, mark)
		if !ok {
			continue
		}
		f := strings.Split(rest, "\t")
		if len(f) < 2 {
			return nil, []byte(line), errors.New("go list gave a line without a folder")
		}
		pkg, dir := goPackage{path: f[0]}, f[1]
		if w.contained() {
			dir = fromBox(root, dir)
		}
		for _, name := range f[2:] {
			names, err := testsIn(filepath.Join(filepath.FromSlash(dir), name))
			if err != nil {
				return nil, []byte(err.Error()), err
			}
			pkg.tests = append(pkg.tests, names...)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil, nil
}

// fromBox turns a folder as the container names it (/jm/m0/sub) into the same folder under root.
func fromBox(root, dir string) string {
	if rest, ok := strings.CutPrefix(dir+"/", sandbox.FirstMount+"/"); ok {
		return filepath.Join(root, filepath.FromSlash(rest))
	}
	return dir
}

// testsIn names the tests, fuzz tests and examples one file declares, by the rule `go test` itself
// uses. TestMain is not a test, a benchmark does not run unless asked for, and an example runs only
// when a comment says what it must print.
func testsIn(file string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if isTest(fn, "Test", "T") || isTest(fn, "Fuzz", "F") {
			out = append(out, fn.Name.Name)
		}
	}
	for _, e := range doc.Examples(f) {
		if e.Output != "" || e.EmptyOutput {
			out = append(out, "Example"+e.Name)
		}
	}
	return out, nil
}

func isTest(fn *ast.FuncDecl, prefix, arg string) bool {
	rest, ok := strings.CutPrefix(fn.Name.Name, prefix)
	if r, _ := utf8.DecodeRuneInString(rest); !ok || rest != "" && unicode.IsLower(r) {
		return false
	}
	p := fn.Type.Params.List
	if len(p) != 1 || len(p[0].Names) > 1 {
		return false
	}
	ptr, ok := p[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch x := ptr.X.(type) {
	case *ast.Ident:
		return x.Name == arg
	case *ast.SelectorExpr:
		return x.Sel.Name == arg
	}
	return false
}

// lostResult is a result that `go test -json` passes on as output, which it does when the test last
// printed a full 4096 bytes without ending the line. The line names its test; the event may name
// another one that runs at the same time. A line that a test logs starts with spaces and is none.
var lostResult = regexp.MustCompile(`^(?:[^ ].*)?\x16--- (PASS|FAIL|SKIP): (\S+) \(`)

// testLimit is how long the tests of one package may take. Go's own 10 minutes are too few for a
// low-spec machine that is busy, and a healthy run then reads as a failure. It is less than the
// check's 30 minutes, because Go names the test that hangs and a check that is cut off can't. A
// package that starts late can still meet the 30 minutes first. A variable for the tests.
var testLimit = 25 * time.Minute

// checkTests runs the Go tests uncached, reads the results from the JSON event stream, and holds
// them to the tests the files declare. A program that ends itself with status 0 (from an init
// function, or part-way through a test) is a pass to `go test`, so a passing exit code and passing
// package lines say nothing about whether the tests ran.
func checkTests(ctx context.Context, w where, root string, sealed bool) Check {
	c := Check{Name: "go test"}
	want, out, err := listTests(ctx, w, root)
	if why := w.notRun(err, "go"); why != "" {
		c.Status, c.Summary, c.Details = Unchecked, why, lastLines(out, 5)
		return c
	}
	if err != nil {
		c.Status, c.Summary, c.Details = Fail, "the packages and their tests cannot be listed", lastLines(out, 15)
		return c
	}
	out, err = w.run(ctx, root, readOnly(root), "go", "test", "-count=1", "-timeout="+testLimit.String(), "-json", "./...")
	if why := w.notRun(err, "go"); why != "" {
		c.Status, c.Summary, c.Details = Unchecked, why, lastLines(out, 5)
		return c
	}
	var passed, failed, skipped int
	var failures, tail []string // failures are a package and a test, as in ended
	said := printed{}
	pkgs := map[string]string{}
	late := map[string]bool{}
	ended := map[string]bool{} // package and test, for every test that reported how it ended
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var ev struct {
			Action, Package, Test, Output string
			Elapsed                       float64
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			tail = append(tail, sc.Text()) // build errors are plain text
			continue
		}
		if m := lostResult.FindStringSubmatch(ev.Output); m != nil {
			ev.Action, ev.Test = strings.ToLower(m[1]), m[2]
		}
		if ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip" {
			ended[ev.Package+" "+ev.Test] = true
		}
		if ev.Output != "" {
			said.add(ev.Package+" "+ev.Test, ev.Output)
		}
		if ev.Action == "pass" || ev.Action == "skip" {
			delete(said, ev.Package+" "+ev.Test)
		}
		switch {
		case ev.Action == "build-output":
			tail = append(tail, strings.TrimRight(ev.Output, "\n"))
		case ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip"):
			pkgs[ev.Package] = ev.Action
			// By the time and not by what Go prints then: a test can print that too.
			late[ev.Package] = ev.Elapsed >= testLimit.Seconds()
		case ev.Test != "" && ev.Action == "pass":
			passed++
		case ev.Test != "" && ev.Action == "skip":
			skipped++
		case ev.Test != "" && ev.Action == "fail":
			failed++
			failures = append(failures, ev.Package+" "+ev.Test)
		}
	}
	var failedPkgs []string
	for p, a := range pkgs {
		if a == "fail" {
			failedPkgs = append(failedPkgs, p)
		}
	}
	sort.Strings(failedPkgs)
	var silent []string
	for _, p := range want {
		if !ended[p.path+" "] {
			silent = append(silent, p.path+": the test program ended before it was done")
		}
		for _, t := range p.tests {
			if !ended[p.path+" "+t] {
				silent = append(silent, p.path+" "+t+": gave no result")
			}
		}
	}
	switch {
	case err != nil || failed > 0 || len(failedPkgs) > 0:
		c.Status = Fail
		c.Summary = fmt.Sprintf("%d test(s) failed in %d package(s); %d passed", failed, len(failedPkgs), passed)
		for _, name := range failures {
			c.Details = append(c.Details, clip(name)) // a test can print a result with any name
		}
		c.Details = append(c.Details, lastLines([]byte(strings.Join(tail, "\n")), 15)...)
		for _, p := range failedPkgs {
			why := ""
			if late[p] {
				why = " (stopped at the time limit of " + testLimit.String() + " for one package)"
			}
			c.Details = append(c.Details, "package failed: "+p+why)
		}
		c.Details = append(c.Details, said.explain(failures, failedPkgs)...)
	case len(silent) > 0:
		c.Status = Fail
		c.Summary = fmt.Sprintf("Go reported a pass, but %d test(s) or package(s) never gave a result", len(silent))
		c.Details = silent[:min(len(silent), 20)]
	case passed == 0:
		c.Status, c.Summary = Fail, "no test ran: an empty test run proves nothing"
	default:
		c.Status = Pass
		c.Summary = fmt.Sprintf("%d tests passed in %d packages, run fresh (no cached results)", passed, len(pkgs))
		if skipped > 0 {
			c.Summary += fmt.Sprintf("; %d skipped themselves", skipped)
			if !sealed {
				c.Details = append([]string{"places where a test can skip (unsealed, so review them):"}, skipSites(root)...)
			}
		}
	}
	return c
}

// printed holds what the tests that have not passed printed, by package and test. A failure that does
// not come back can be explained only by what it said the one time.
type printed map[string]*lines

// lines keeps the first and the last lines, and how the latest panic began, each for itself: a test
// that only talks of panics must not push out why it failed.
type lines struct {
	first, last, why []*line // a line can be in several
	now              *line
	open             bool // now goes on
}

type line struct {
	number int
	text   string
}

const (
	keptLines = 10 // of first, last and why each
	keptTests = 8
	keptWidth = 300
)

// frame is what go test itself prints around the output of tests.
var frame = regexp.MustCompile(`^=== (RUN|PAUSE|CONT|NAME|ATTR|ARTIFACTS) `)

func (p printed) add(key, out string) {
	l := p[key]
	if l == nil {
		l = &lines{}
		p[key] = l
	}
	for _, part := range strings.SplitAfter(out, "\n") {
		text := strings.TrimRight(part, "\r\n")
		if part == "" || !l.open && frame.MatchString(text) {
			continue
		}
		l.put(text)
		l.open = !strings.HasSuffix(part, "\n")
	}
}

var panics = regexp.MustCompile(`panic: |fatal error: `)

func (l *lines) put(text string) {
	at := panics.FindStringIndex(text)
	if at != nil && at[0] > keptWidth/2 { // it would be cut off with the end of a long line
		l.put(text[:at[0]])
		l.open = false
		l.put(text[at[0]:])
		return
	}
	if l.open && at == nil {
		l.now.text = clip(l.now.text + clip(text))
		return
	}
	n := 1
	if l.now != nil {
		n = l.now.number + 1
	}
	l.now = &line{n, clip(text)}
	if len(l.first) < keptLines {
		l.first = append(l.first, l.now)
	}
	if l.last = append(l.last, l.now); len(l.last) > keptLines {
		l.last = slices.Delete(l.last, 0, 1)
	}
	if at != nil && len(l.why) == keptLines {
		l.why = nil
	}
	if (at != nil || len(l.why) > 0) && len(l.why) < keptLines {
		l.why = append(l.why, l.now)
	}
}

// show puts the kept lines in order and says how many are missing between them.
func (l *lines) show() (out []string) {
	all := slices.Concat(l.first, l.why, l.last)
	slices.SortStableFunc(all, func(a, b *line) int { return a.number - b.number })
	before := 0
	for _, x := range slices.Compact(all) {
		if left := x.number - before - 1; left > 0 {
			out = append(out, fmt.Sprintf("  (%d lines not kept)", left))
		}
		out, before = append(out, "  | "+x.text), x.number
	}
	return out
}

// clip shortens a line and takes out what could move the cursor of a terminal or turn the text round.
func clip(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s[:min(len(s), 4*keptWidth)], ""))
	if r := []rune(s); len(r) > keptWidth {
		return string(r[:keptWidth])
	}
	return s
}

// explain shows what the failed tests printed, and in a failed package those that never ended (out of
// time, a panic, an exit). The package's own output is shown when no test of it failed, or when it
// panicked. Each line is marked: a test can print anything, also what looks like a line of this check.
func (p printed) explain(failures, failedPkgs []string) (out []string) {
	failed, some := map[string]bool{}, map[string]bool{}
	for _, key := range failures {
		pkg, _, _ := strings.Cut(key, " ")
		failed[key], some[pkg] = true, true
	}
	var hung, own []string
	for key, l := range p {
		pkg, test, _ := strings.Cut(key, " ")
		switch {
		case !slices.Contains(failedPkgs, pkg) || failed[key]:
		case test != "":
			hung = append(hung, key)
		case !some[pkg] || len(l.why) > 0:
			own = append(own, key)
		}
	}
	slices.Sort(hung)
	slices.Sort(own)
	// No kind may take all the places.
	h, o := min(len(hung), keptTests/2), min(len(own), keptTests/4)
	shown := 0
	for _, key := range slices.Concat(hung[:h], own[:o], failures, hung[h:], own[o:]) {
		l := p[key]
		if l == nil || l.now == nil {
			continue
		}
		if shown++; shown <= keptTests {
			out = append(append(out, "printed by "+clip(strings.TrimSpace(key))+":"), l.show()...)
		}
	}
	if shown > keptTests {
		out = append(out, fmt.Sprintf("(%d more printed something; run them alone to see it)", shown-keptTests))
	}
	return out
}

var axiomLine = regexp.MustCompile(`^'([^']+)' (depends on axioms: \[([^\]]*)\]|does not depend on any axioms)`)

// ParseAudit reads `#print axioms` output and returns problems: required theorems that are absent,
// and theorems resting on a non-standard axiom.
func ParseAudit(out string, required []string) (problems []string, seen int) {
	found := map[string][]string{}
	// A long axiom list wraps over several lines; join continuation lines first.
	joined := regexp.MustCompile(`\n\s+`).ReplaceAllString(strings.ReplaceAll(out, "\r\n", "\n"), " ")
	for _, line := range strings.Split(joined, "\n") {
		m := axiomLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		var ax []string
		for _, a := range strings.Split(m[3], ",") {
			if a = strings.TrimSpace(a); a != "" {
				ax = append(ax, a)
			}
		}
		found[m[1]] = ax
	}
	for _, name := range required {
		ax, ok := found[name]
		if !ok {
			problems = append(problems, name+": not proved (the checker did not report it)")
			continue
		}
		seen++
		for _, a := range ax {
			if !slices.Contains(standardAxioms, a) {
				problems = append(problems, fmt.Sprintf("%s: rests on %s, which is not a standard axiom", name, a))
			}
		}
	}
	return problems, seen
}

// checkProofs builds the Lean project, audits axioms and regenerates the vectors.
func checkProofs(ctx context.Context, w where, root string, look func(string) (string, error)) []Check {
	build := Check{Name: "lean build"}
	audit := Check{Name: "proof audit"}
	vec := Check{Name: "vectors"}
	proofs := filepath.Join(root, "proofs")
	if _, err := os.Stat(filepath.Join(proofs, "lakefile.toml")); err != nil {
		build.Status, build.Summary = Unchecked, "no proofs/ project here"
		return []Check{build}
	}
	unchecked := func(why string) []Check {
		build.Status, build.Summary = Unchecked, why
		audit.Status, audit.Summary = Unchecked, "needs Lean"
		vec.Status, vec.Summary = Unchecked, "needs Lean; the committed vectors were not compared with the Lean definitions"
		return []Check{build, audit, vec}
	}
	// Directly, lake is this machine's and runs in the project folder. Contained, it is the
	// image's, and it runs in a scratch copy: lake writes its build into the project folder, and
	// the repository is not writable from a container.
	lake, dir := "lake", proofs
	var mounts []sandbox.Mount
	if w.contained() {
		scratch, err := copyProofs(proofs)
		if scratch != "" {
			defer removeScratch(w, scratch)
		}
		if err != nil {
			return unchecked("the proofs were NOT checked: they could not be copied to a scratch folder for the sandbox: " + err.Error())
		}
		dir, mounts = scratch, []sandbox.Mount{{Host: scratch}}
	} else {
		var err error
		if lake, err = look("lake"); err != nil {
			return unchecked("Lean is not installed on this machine (no `lake` on PATH), so the proofs were NOT checked here")
		}
	}
	t := time.Now()
	out, err := w.run(ctx, dir, mounts, lake, "build")
	build.Seconds = time.Since(t).Seconds()
	if why := w.notRun(err, "lake"); why != "" {
		build.Details = lastLines(out, 5)
		return unchecked("the proofs were " + why)
	}
	if err != nil {
		build.Status, build.Summary, build.Details = Fail, "the proofs do not check", lastLines(out, 30)
		audit.Status, audit.Summary = Unchecked, "the build failed"
		vec.Status, vec.Summary = Unchecked, "the build failed"
		return []Check{build, audit, vec}
	}
	build.Status, build.Summary = Pass, "every proof file was accepted by Lean"

	t = time.Now()
	out, err = w.run(ctx, dir, mounts, lake, "env", "lean", "Audit.lean")
	audit.Seconds = time.Since(t).Seconds()
	problems, seen := ParseAudit(string(out), RequiredTheorems)
	switch {
	case err != nil:
		audit.Status, audit.Summary, audit.Details = Fail, "the axiom audit did not run", lastLines(out, 20)
	case len(problems) > 0:
		audit.Status, audit.Summary, audit.Details = Fail, fmt.Sprintf("%d of %d required theorems are missing or rest on a non-standard axiom", len(problems), len(RequiredTheorems)), problems
	default:
		audit.Status, audit.Summary = Pass, fmt.Sprintf("all %d required theorems are proved from standard axioms only", seen)
	}

	t = time.Now()
	out, err = w.run(ctx, dir, mounts, lake, "exe", "vectors")
	vec.Seconds = time.Since(t).Seconds()
	want, rerr := os.ReadFile(filepath.Join(proofs, "vectors.jsonl"))
	norm := func(b []byte) string { return strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")) }
	switch {
	case err != nil:
		vec.Status, vec.Summary, vec.Details = Fail, "the vector generator did not run", lastLines(out, 20)
	case rerr != nil:
		vec.Status, vec.Summary = Fail, "proofs/vectors.jsonl is missing: the Go tests have nothing from Lean to run against"
	case norm(out) != norm(want):
		vec.Status = Fail
		vec.Summary = "the committed vectors are not what the Lean definitions produce: the code is being tested against something the proofs are not about"
		vec.Details = []string{"regenerate with: jm check vectors (operator), then review the diff"}
	default:
		vec.Status, vec.Summary = Pass, fmt.Sprintf("%d vectors regenerated by Lean match the committed file the Go tests use", strings.Count(norm(out), "\n")+1)
	}
	return []Check{build, audit, vec}
}

// maxProofCopy bounds the scratch copy. Proof sources are kilobytes; a project that is not is
// either a mistake or an attempt to fill the judge's disk.
const maxProofCopy = 256 << 20

// copyProofs copies the proof project, without lake's build folder, into a new scratch folder.
// Only regular files are copied (a link in the repository is not followed out of it), streamed
// rather than read into memory, and only up to maxProofCopy in total.
func copyProofs(proofs string) (string, error) {
	scratch, err := os.MkdirTemp("", "jm-proofs-")
	if err != nil {
		return "", err
	}
	left := int64(maxProofCopy)
	return scratch, filepath.WalkDir(proofs, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(proofs, p)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir() && d.Name() == ".lake":
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(filepath.Join(scratch, rel), 0o755)
		case !d.Type().IsRegular():
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(filepath.Join(scratch, rel), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		n, err := io.Copy(out, io.LimitReader(in, left+1))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if left -= n; err == nil && left < 0 {
			err = fmt.Errorf("the proof project is larger than %d MB", maxProofCopy>>20)
		}
		return err
	})
}

// removeScratch deletes the scratch copy. Where the engine runs as root (Linux, by default),
// the build folder a container left behind belongs to root and this user cannot delete it, so
// the image is asked to. A folder that still cannot be removed is left in the temp folder.
func removeScratch(w where, scratch string) {
	if os.RemoveAll(scratch) == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, _ = w.run(ctx, scratch, []sandbox.Mount{{Host: scratch}}, "rm", "-rf", ".lake")
	_ = os.RemoveAll(scratch)
}

// Vectors regenerates proofs/vectors.jsonl from the Lean definitions. Operator-only: it changes a
// sealed file.
func Vectors(ctx context.Context, root string, look func(string) (string, error)) (int, error) {
	lake, err := look("lake")
	if err != nil {
		return 0, errors.New("Lean is not installed (no `lake` on PATH)")
	}
	proofs := filepath.Join(root, "proofs")
	if out, err := run(ctx, proofs, lake, "build"); err != nil {
		return 0, fmt.Errorf("the proofs do not build:\n%s", strings.Join(lastLines(out, 20), "\n"))
	}
	out, err := run(ctx, proofs, lake, "exe", "vectors")
	if err != nil {
		return 0, fmt.Errorf("the vector generator failed:\n%s", strings.Join(lastLines(out, 20), "\n"))
	}
	text := strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n")) + "\n"
	if err := store.WriteFileAtomic(filepath.Join(proofs, "vectors.jsonl"), []byte(text), 0o644); err != nil {
		return 0, err
	}
	return strings.Count(text, "\n"), store.WriteFileAtomic(filepath.Join(proofs, "vectors.source"), []byte("lean\n"), 0o644)
}

// Proofs is the fast first pass, for use while a decision is still being designed: the proofs, and
// the agreement between the Lean definitions and the Go functions, without vet or the test suite.
// It signs nothing: it finds mistakes early and is no substitute for Run.
func Proofs(ctx context.Context, root string, look func(string) (string, error)) []Check {
	agree := Check{Name: "agreement"}
	var proofs []Check
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); proofs = checkProofs(ctx, where{}, root, look) }()
	t := time.Now()
	out, err := run(ctx, root, "go", "test", "-count=1", "./internal/rules")
	agree.Seconds = time.Since(t).Seconds()
	if err != nil {
		agree.Status, agree.Summary, agree.Details = Fail, "the Go decisions do not match the Lean definitions", lastLines(out, 20)
	} else {
		agree.Status, agree.Summary = Pass, "the Go decisions give Lean's answer on every committed vector"
	}
	wg.Wait()
	return append(append([]Check{scanLean(root)}, proofs...), agree)
}

// Run performs the whole check and writes a signed receipt.
func Run(ctx context.Context, opt Options) (Receipt, string, error) {
	root, err := filepath.Abs(opt.Root)
	if err != nil {
		return Receipt{}, "", err
	}
	if opt.LookPath == nil {
		opt.LookPath = exec.LookPath
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 30 * time.Minute
	}
	if store.Overlaps(opt.Home, root) {
		return Receipt{}, "", errors.New("the repository overlaps JM_HOME")
	}
	key, err := store.Key(opt.Home)
	if err != nil {
		return Receipt{}, "", err
	}
	if opt.Sandbox == nil {
		// A sandbox.json that cannot be read is an error. Falling back to a direct run would
		// execute the repository's code on the machine the operator meant to keep it off.
		sb, err := sandbox.Open(opt.Home)
		if err != nil {
			return Receipt{}, "", err
		}
		opt.Sandbox = &sb
	}
	w := where{sb: opt.Sandbox}
	ctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	start := time.Now()
	rec := Receipt{Time: start.UTC(), Root: root}
	if w.contained() {
		rec.Sandbox = opt.Sandbox.Describe()
	}

	sealCheck, assets, sealed := checkSeal(opt.Home, root, key)
	rec.Sealed, rec.Assets = sealed && sealCheck.Status == Pass, assets.Digest()
	tree, err := treeManifest(root)
	if err != nil {
		return rec, "", err
	}
	rec.Tree = tree.Digest()

	timed := func(f func() Check) Check {
		t := time.Now()
		c := f()
		if c.Seconds == 0 {
			c.Seconds = time.Since(t).Seconds()
		}
		return c
	}
	jobs := []func() []Check{
		func() []Check { return []Check{timed(func() Check { return scanLean(root) })} },
		func() []Check { return []Check{timed(func() Check { return checkVet(ctx, w, root) })} },
		func() []Check { return []Check{timed(func() Check { return checkTests(ctx, w, root, rec.Sealed) })} },
		func() []Check { return checkProofs(ctx, w, root, opt.LookPath) },
	}
	results := make([][]Check, len(jobs))
	if opt.Serial {
		for i, j := range jobs {
			results[i] = j()
		}
	} else {
		var wg sync.WaitGroup
		for i, j := range jobs {
			wg.Add(1)
			go func() { defer wg.Done(); results[i] = j() }()
		}
		wg.Wait()
	}
	rec.Checks = []Check{sealCheck}
	for _, r := range results {
		rec.Checks = append(rec.Checks, r...)
	}
	if src, _ := os.ReadFile(filepath.Join(root, "proofs", "vectors.source")); strings.TrimSpace(string(src)) == "transliteration" {
		for i := range rec.Checks {
			if rec.Checks[i].Name == "vectors" && rec.Checks[i].Status == Unchecked {
				rec.Checks[i].Details = append(rec.Checks[i].Details, "proofs/vectors.source says the committed vectors were written by hand-translating the Lean definitions, not produced by Lean")
			}
		}
	}

	rec.Verdict = "PASS"
	for _, c := range rec.Checks {
		rec.SerialSec += c.Seconds
		switch c.Status {
		case Fail:
			rec.Verdict = "FAIL"
		case Unchecked:
			if rec.Verdict == "PASS" {
				rec.Verdict = "INCOMPLETE"
			}
		}
	}
	rec.WallSec = time.Since(start).Seconds()
	if rec.ID, err = store.NewRunID(); err != nil {
		return rec, "", err
	}
	if rec.MAC, err = mac(key, withoutMAC(rec)); err != nil {
		return rec, "", err
	}
	b, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return rec, "", err
	}
	d := dir(opt.Home, root)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return rec, "", err
	}
	path := filepath.Join(d, "receipt-"+rec.ID+".json")
	return rec, path, store.WriteFileAtomic(path, b, 0o600)
}

func withoutMAC(r Receipt) Receipt { r.MAC = ""; return r }

// Verify checks a receipt's signature and whether the tree it vouches for is the tree on disk.
func Verify(home, path string) (Receipt, error) {
	var r Receipt
	b, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("not a receipt: %w", err)
	}
	key, err := store.Key(home)
	if err != nil {
		return r, err
	}
	want, err := mac(key, withoutMAC(r))
	if err != nil || !hmac.Equal([]byte(want), []byte(r.MAC)) {
		return r, errors.New("the receipt's signature is wrong: it was edited, or was not written by this JM_HOME")
	}
	tree, err := treeManifest(r.Root)
	if err != nil {
		return r, err
	}
	if tree.Digest() != r.Tree {
		return r, errors.New("the receipt is genuine, but the code has changed since it was written: it does not vouch for what is on disk now")
	}
	return r, nil
}

// Latest returns the newest receipt path for a repository.
func Latest(home, root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	ents, err := os.ReadDir(dir(home, root))
	if err != nil {
		return "", errors.New("no receipts for this repository yet (run jm check)")
	}
	for i := len(ents) - 1; i >= 0; i-- {
		if strings.HasPrefix(ents[i].Name(), "receipt-") {
			return filepath.Join(dir(home, root), ents[i].Name()), nil
		}
	}
	return "", errors.New("no receipts for this repository yet (run jm check)")
}
