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
//     output, not from an exit code alone.
//   - Receipt. The verdict is signed with the key in JM_HOME together with a hash of the tree it
//     was computed for. "The checks passed" is then a file anyone can verify, not a sentence.
//
// The checks run at the same time (vet, tests and proofs do not depend on each other), so the
// whole gate takes as long as its slowest part instead of the sum.
//
// Limit, as elsewhere in this toolkit: an agent running as the same OS user can read JM_HOME and
// so could forge a seal or receipt. Run it as a separate user (or keep JM_HOME on media the agent
// cannot read) when that matters. See ARCHITECTURE.md.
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
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/seal"
	"junkmaxxer/internal/store"
)

// CheckAssets are the files that do the checking. Changing any of them changes what "pass" means,
// so they are what the seal covers.
var CheckAssets = []string{
	"**/*_test.go", "go.mod",
	"proofs/*.lean", "proofs/**/*.lean", "proofs/lakefile.toml", "proofs/lean-toolchain",
	"proofs/vectors.jsonl", "proofs/vectors.source",
	".github/workflows/**",
	"DIRECTIVE.md", "internal/directive/**", "internal/gate/**",
}

// treeGlobs is everything a receipt vouches for.
var treeGlobs = []string{"**/*.go", "go.mod", "proofs/*.lean", "proofs/**/*.lean", "proofs/lakefile.toml", "proofs/lean-toolchain", "proofs/vectors.jsonl"}

var ignoreDirs = []string{".git", ".lake", "node_modules", "bin", "dist"}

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
	MAC       string    `json:"mac,omitempty"`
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
}

func dir(home, root string) string {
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
	m, err := seal.Build(root, CheckAssets, ignoreDirs)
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

func checkSeal(home, root string, key []byte) (Check, seal.Manifest, bool) {
	c := Check{Name: "seal"}
	cur, err := seal.Build(root, CheckAssets, ignoreDirs)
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
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	return buf.Bytes(), err
}

func lastLines(b []byte, n int) []string {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
	lines = lines[max(0, len(lines)-n):]
	for i := range lines {
		if len(lines[i]) > 300 {
			lines[i] = lines[i][:300]
		}
	}
	return lines
}

func checkVet(ctx context.Context, root string) Check {
	c := Check{Name: "go vet"}
	out, err := run(ctx, root, "go", "vet", "./...")
	if err != nil {
		c.Status, c.Summary, c.Details = Fail, "go vet reported problems", lastLines(out, 20)
		return c
	}
	c.Status, c.Summary = Pass, "no findings"
	return c
}

// checkTests runs the Go tests uncached and counts results from the JSON event stream.
func checkTests(ctx context.Context, root string, sealed bool) Check {
	c := Check{Name: "go test"}
	out, err := run(ctx, root, "go", "test", "-count=1", "-json", "./...")
	var passed, failed, skipped int
	var failures, tail []string
	pkgs := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var ev struct {
			Action, Package, Test, Output string
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			tail = append(tail, sc.Text()) // build errors are plain text
			continue
		}
		switch {
		case ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip"):
			pkgs[ev.Package] = ev.Action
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
	switch {
	case err != nil || failed > 0 || len(failedPkgs) > 0:
		c.Status = Fail
		c.Summary = fmt.Sprintf("%d test(s) failed in %d package(s); %d passed", failed, len(failedPkgs), passed)
		c.Details = append(failures, lastLines([]byte(strings.Join(tail, "\n")), 15)...)
		for _, p := range failedPkgs {
			c.Details = append(c.Details, "package failed: "+p)
		}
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
func checkProofs(ctx context.Context, root string, look func(string) (string, error)) []Check {
	build := Check{Name: "lean build"}
	audit := Check{Name: "proof audit"}
	vec := Check{Name: "vectors"}
	proofs := filepath.Join(root, "proofs")
	if _, err := os.Stat(filepath.Join(proofs, "lakefile.toml")); err != nil {
		build.Status, build.Summary = Unchecked, "no proofs/ project here"
		return []Check{build}
	}
	lake, err := look("lake")
	if err != nil {
		msg := "Lean is not installed on this machine (no `lake` on PATH), so the proofs were NOT checked here"
		build.Status, build.Summary = Unchecked, msg
		audit.Status, audit.Summary = Unchecked, "needs Lean"
		vec.Status, vec.Summary = Unchecked, "needs Lean; the committed vectors were not compared with the Lean definitions"
		return []Check{build, audit, vec}
	}
	t := time.Now()
	out, err := run(ctx, proofs, lake, "build")
	build.Seconds = time.Since(t).Seconds()
	if err != nil {
		build.Status, build.Summary, build.Details = Fail, "the proofs do not check", lastLines(out, 30)
		audit.Status, audit.Summary = Unchecked, "the build failed"
		vec.Status, vec.Summary = Unchecked, "the build failed"
		return []Check{build, audit, vec}
	}
	build.Status, build.Summary = Pass, "every proof file was accepted by Lean"

	t = time.Now()
	out, err = run(ctx, proofs, lake, "env", "lean", "Audit.lean")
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
	out, err = run(ctx, proofs, lake, "exe", "vectors")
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
	ctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	start := time.Now()
	rec := Receipt{Time: start.UTC(), Root: root}

	sealCheck, assets, sealed := checkSeal(opt.Home, root, key)
	rec.Sealed, rec.Assets = sealed && sealCheck.Status == Pass, assets.Digest()
	tree, err := seal.Build(root, treeGlobs, ignoreDirs)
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
		func() []Check { return []Check{timed(func() Check { return checkVet(ctx, root) })} },
		func() []Check { return []Check{timed(func() Check { return checkTests(ctx, root, rec.Sealed) })} },
		func() []Check { return checkProofs(ctx, root, opt.LookPath) },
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
	tree, err := seal.Build(r.Root, treeGlobs, ignoreDirs)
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
