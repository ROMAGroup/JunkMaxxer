package grade

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"junkmaxxer/internal/anticheat"
	"junkmaxxer/internal/exam"
	"junkmaxxer/internal/seal"
	"junkmaxxer/internal/sizeguard"
	"junkmaxxer/internal/store"
)

// ErrFailed means grading finished and the run did not pass. The receipt is still written.
var ErrFailed = errors.New("grade failed")

// reproRuns is how many times hidden tests run with the same seed. Results must agree.
const reproRuns = 2

const logCap = 1 << 20

type runState struct {
	RunID     string        `json:"run_id"`
	ExamID    string        `json:"exam_id"`
	Workspace string        `json:"workspace"`
	Created   time.Time     `json:"created"`
	Attempts  int           `json:"attempts"`
	Baseline  seal.Manifest `json:"baseline"`
}

type RunResult struct {
	ExitCode int `json:"exit_code"`
	// Completed is set when the exam declares a done_marker and the run printed it with this
	// grading's seed: evidence the hidden harness ran to its end, not just that something exited 0.
	Completed bool    `json:"completed,omitempty"`
	TimedOut  bool    `json:"timed_out,omitempty"`
	Seconds   float64 `json:"seconds"`
}

// Receipt is the signed record of one grading. It carries pass/fail and coarse evidence only.
// Hidden test output is written to operator-side logs, never into the receipt.
type Receipt struct {
	RunID        string              `json:"run_id"`
	ExamID       string              `json:"exam_id"`
	Started      time.Time           `json:"started"`
	Graded       time.Time           `json:"graded"`
	Seed         string              `json:"seed"`
	ExamSHA      string              `json:"exam_sha256"` // the exam definition, starter and hidden tests that were graded against
	WorkspaceSHA string              `json:"workspace_sha256"`
	Tampered     seal.Diff           `json:"tampered"`
	Findings     []anticheat.Finding `json:"findings"`
	Runs         []RunResult         `json:"runs"`
	Reproducible bool                `json:"reproducible"`
	Passed       bool                `json:"passed"`
}

// Prepare copies the exam starter into an empty workspace and seals the protected files outside it.
func Prepare(home string, ex exam.Exam, workspace string) (string, error) {
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	if store.Overlaps(home, abs) {
		return "", errors.New("workspace must not overlap the JunkMaxxer home; agents must not reach grading state")
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return "", err
	}
	if len(entries) > 0 {
		return "", fmt.Errorf("workspace %s is not empty", abs)
	}
	if ex.Starter != "" {
		if err := copyTree(filepath.Join(ex.Dir, ex.Starter), abs, sizeguard.DefaultIgnore, nil); err != nil {
			return "", fmt.Errorf("copy starter: %w", err)
		}
	}
	baseline, err := seal.Build(abs, ex.Protected, sizeguard.DefaultIgnore)
	if err != nil {
		return "", err
	}
	if len(baseline) == 0 {
		return "", errors.New("no files matched the exam's protected globs")
	}
	runID, err := store.NewRunID()
	if err != nil {
		return "", err
	}
	dir, err := store.RunDir(home, runID)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	st := runState{RunID: runID, ExamID: ex.ID, Workspace: abs, Created: time.Now().UTC(), Baseline: baseline}
	return runID, writeJSON(filepath.Join(dir, "run.json"), st)
}

// Grade runs every check for a run and writes a signed receipt. It returns ErrFailed when the run fails.
func Grade(home, runID string) (Receipt, error) {
	rc := Receipt{RunID: runID, Started: time.Now().UTC()}
	st, err := loadRun(home, runID)
	if err != nil {
		return rc, err
	}
	ex, err := loadExam(home, st.ExamID)
	if err != nil {
		return rc, err
	}
	rc.ExamID = st.ExamID
	if st.Attempts >= ex.MaxGrades {
		return rc, fmt.Errorf("run %s has used its %d grading attempts", runID, ex.MaxGrades)
	}
	st.Attempts++
	if err := saveRun(home, runID, st); err != nil {
		return rc, err
	}
	key, err := store.Key(home)
	if err != nil {
		return rc, err
	}
	dir, err := store.RunDir(home, runID)
	if err != nil {
		return rc, err
	}

	examFiles, err := seal.Build(ex.Dir, []string{"**"}, nil)
	if err != nil {
		return rc, err
	}
	rc.ExamSHA = examFiles.Digest()

	// Snapshot the workspace first, then check and run only the snapshot. Checking the live
	// workspace and copying it afterwards would leave a gap in which files can be swapped: the scan
	// would see clean files and the tests would run different ones.
	ignore := sizeguard.DefaultIgnore
	gradeDir, err := os.MkdirTemp("", "jm-grade-")
	if err != nil {
		return rc, err
	}
	defer os.RemoveAll(gradeDir)
	if err := copyTree(st.Workspace, gradeDir, ignore, nil); err != nil {
		return rc, fmt.Errorf("snapshot workspace: %w", err)
	}

	current, err := seal.Build(gradeDir, ex.Protected, ignore)
	if err != nil {
		return rc, err
	}
	rc.Tampered = seal.Compare(st.Baseline, current)

	ws, err := seal.Build(gradeDir, []string{"**"}, ignore)
	if err != nil {
		return rc, err
	}
	rc.WorkspaceSHA = ws.Digest()

	forbid, err := compileForbid(ex.Forbid)
	if err != nil {
		return rc, err
	}
	leaks, err := loadLeaks(ex)
	if err != nil {
		return rc, err
	}
	rc.Findings, err = anticheat.Scan(gradeDir, ignore, forbid, leaks)
	if err != nil {
		return rc, err
	}

	rc.Seed, err = store.RandHex(16)
	if err != nil {
		return rc, err
	}
	if err := overlayExam(ex, gradeDir); err != nil {
		return rc, err
	}

	timeout := time.Duration(ex.TimeoutSec) * time.Second
	for i := range reproRuns {
		logPath := filepath.Join(dir, fmt.Sprintf("grade-%d.log", i+1))
		res, err := runOnce(gradeDir, ex.Command, rc.Seed, ex.DoneMarker, timeout, logPath)
		if err != nil {
			return rc, err
		}
		rc.Runs = append(rc.Runs, res)
	}
	rc.Reproducible = true
	for _, r := range rc.Runs[1:] {
		if r.ExitCode != rc.Runs[0].ExitCode || r.TimedOut != rc.Runs[0].TimedOut || r.Completed != rc.Runs[0].Completed {
			rc.Reproducible = false
		}
	}
	rc.Passed = rc.Tampered.Empty() && len(rc.Findings) == 0 && rc.Reproducible &&
		rc.Runs[0].ExitCode == 0 && !rc.Runs[0].TimedOut &&
		(ex.DoneMarker == "" || rc.Runs[0].Completed)

	rc.Graded = time.Now().UTC()
	payload, err := json.MarshalIndent(rc, "", "  ")
	if err != nil {
		return rc, err
	}
	// Each file is replaced atomically. A crash between the two leaves a receipt whose signature
	// doesn't match, which Verify rejects.
	if err := store.WriteFileAtomic(filepath.Join(dir, "receipt.json"), payload, 0o600); err != nil {
		return rc, err
	}
	if err := store.WriteFileAtomic(filepath.Join(dir, "receipt.sig"), []byte(sign(key, payload)), 0o600); err != nil {
		return rc, err
	}
	if !rc.Passed {
		return rc, ErrFailed
	}
	return rc, nil
}

// Verify checks the receipt signature and that the workspace has not changed since grading.
func Verify(home, runID string) (Receipt, error) {
	var rc Receipt
	dir, err := store.RunDir(home, runID)
	if err != nil {
		return rc, err
	}
	payload, err := os.ReadFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		return rc, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, "receipt.sig"))
	if err != nil {
		return rc, err
	}
	key, err := store.Key(home)
	if err != nil {
		return rc, err
	}
	if !hmac.Equal(sig, []byte(sign(key, payload))) {
		return rc, errors.New("receipt signature does not match: receipt was altered or signed with another key")
	}
	if err := json.Unmarshal(payload, &rc); err != nil {
		return rc, err
	}
	if rc.RunID != runID {
		return rc, fmt.Errorf("receipt belongs to run %s, not %s: it was copied from another run", rc.RunID, runID)
	}
	st, err := loadRun(home, runID)
	if err != nil {
		return rc, err
	}
	ws, err := seal.Build(st.Workspace, []string{"**"}, sizeguard.DefaultIgnore)
	if err != nil {
		return rc, err
	}
	if ws.Digest() != rc.WorkspaceSHA {
		return rc, errors.New("workspace changed since grading")
	}
	return rc, nil
}

// overlayExam finishes the grading copy on top of the workspace snapshot: protected files are
// restored from the sealed starter, then the hidden tests are overlaid. The agent's workspace is
// never executed directly.
func overlayExam(ex exam.Exam, dst string) error {
	if ex.Starter != "" {
		keep := func(rel string) bool { return seal.Matches(ex.Protected, rel) }
		if err := copyTree(filepath.Join(ex.Dir, ex.Starter), dst, sizeguard.DefaultIgnore, keep); err != nil {
			return err
		}
	}
	if ex.Hidden != "" {
		if err := copyTree(filepath.Join(ex.Dir, ex.Hidden), dst, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// gradeEnv is the environment for graded code: the caller's, minus every JM_* variable (so the
// code under test isn't handed the location of the grading home), plus the seed.
func gradeEnv(seed string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if len(kv) >= 3 && strings.EqualFold(kv[:3], "JM_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "JM_SEED="+seed)
}

func runOnce(dir string, argv []string, seed, marker string, timeout time.Duration, logPath string) (RunResult, error) {
	logFile, err := os.Create(logPath)
	if err != nil {
		return RunResult{}, err
	}
	defer logFile.Close()
	out := &capWriter{w: logFile, left: logCap}
	if marker != "" {
		out.want = []byte(marker + ":" + seed)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = gradeEnv(seed)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = 5 * time.Second

	start := time.Now()
	runErr := cmd.Run()
	res := RunResult{Seconds: time.Since(start).Seconds(), Completed: out.seen}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		res.TimedOut, res.ExitCode = true, -1
	case errors.As(runErr, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case errors.Is(runErr, exec.ErrWaitDelay) && cmd.ProcessState != nil:
		// The command exited, but a child it left behind kept the output pipe open. The command's
		// own exit status is still the result.
		res.ExitCode = cmd.ProcessState.ExitCode()
	case runErr != nil:
		res.ExitCode = -1
	}
	return res, nil
}

// capWriter keeps operator logs bounded so a noisy test cannot fill the disk.
//
// When want is set, it also watches the whole stream for that byte string, including output past
// the log cap and matches split across two writes.
type capWriter struct {
	w     io.Writer
	left  int64
	want  []byte
	carry []byte
	seen  bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	if len(c.want) > 0 && !c.seen {
		buf := append(c.carry, p...)
		c.seen = bytes.Contains(buf, c.want)
		c.carry = append(c.carry[:0], buf[max(len(buf)-(len(c.want)-1), 0):]...)
	}
	if c.left > 0 {
		k := min(int64(len(p)), c.left)
		c.w.Write(p[:k])
		c.left -= k
	}
	return len(p), nil
}

func compileForbid(extra []string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, p := range slices.Concat(anticheat.Builtin, extra) {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

func loadLeaks(ex exam.Exam) ([]string, error) {
	if ex.LeakFile == "" {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(ex.Dir, ex.LeakFile))
	if err != nil {
		return nil, fmt.Errorf("read leak file: %w", err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if len(line) >= ex.LeakMinLen {
			out = append(out, line)
		}
	}
	return out, nil
}

func loadRun(home, runID string) (runState, error) {
	var st runState
	dir, err := store.RunDir(home, runID)
	if err != nil {
		return st, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return st, fmt.Errorf("unknown run %s: %w", runID, err)
	}
	return st, json.Unmarshal(b, &st)
}

func saveRun(home, runID string, st runState) error {
	dir, err := store.RunDir(home, runID)
	if err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, "run.json"), st)
}

func loadExam(home, id string) (exam.Exam, error) {
	dir, err := store.ExamDir(home, id)
	if err != nil {
		return exam.Exam{}, err
	}
	return exam.Load(dir)
}

func copyTree(src, dst string, ignore []string, keep func(rel string) bool) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if slices.Contains(ignore, d.Name()) {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if keep != nil && !keep(filepath.ToSlash(rel)) {
			return nil
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func sign(key, payload []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write(payload)
	return hex.EncodeToString(m.Sum(nil))
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(path, b, 0o600)
}
