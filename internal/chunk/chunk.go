// Package chunk splits a task's source into pieces, runs the command on each piece, and keeps a journal
// so an interrupted run resumes instead of starting over. Working space is counted by a ledger against
// the policy's scratch budget. The runner only deletes what it created, inside folders it owns.
package chunk

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/proc"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
)

const logCap = 4 << 20

// Chunk is one piece of the source. Files lists relative paths for split files; Offset is the start
// for split bytes; split none has a single chunk covering everything.
type Chunk struct {
	Index  int      `json:"index"`
	Files  []string `json:"files,omitempty"`
	Offset int64    `json:"offset,omitempty"`
	Size   int64    `json:"size"`
}

// Build measures the source and splits it according to the manifest. It reads metadata only.
func Build(m task.Manifest) ([]Chunk, task.Inventory, error) {
	switch m.Split {
	case "none":
		files, err := walkFiles(m.Source)
		if err != nil {
			return nil, task.Inventory{}, err
		}
		var total int64
		for _, f := range files {
			total += f.Size
		}
		inv := task.Inventory{Bytes: total, Files: len(files), Chunks: 1, LargestChunk: total}
		return []Chunk{{Index: 0, Size: total}}, inv, nil

	case "bytes":
		fi, err := os.Stat(m.Source)
		if err != nil {
			return nil, task.Inventory{}, err
		}
		if !fi.Mode().IsRegular() {
			return nil, task.Inventory{}, fmt.Errorf("split bytes needs a single regular file, %s is not one", m.Source)
		}
		size, step := fi.Size(), m.ChunkMB*task.MB
		if step <= 0 {
			return nil, task.Inventory{}, fmt.Errorf("chunk_mb %d is out of range", m.ChunkMB)
		}
		var cs []Chunk
		for off := int64(0); off < size; off += step {
			cs = append(cs, Chunk{Index: len(cs), Offset: off, Size: min(step, size-off)})
		}
		inv := task.Inventory{Bytes: size, Files: 1, Chunks: len(cs), LargestChunk: min(step, size)}
		return cs, inv, nil

	case "files":
		fi, err := os.Stat(m.Source)
		if err != nil {
			return nil, task.Inventory{}, err
		}
		if !fi.IsDir() {
			return nil, task.Inventory{}, fmt.Errorf("split files needs a directory, %s is not one", m.Source)
		}
		files, err := walkFiles(m.Source)
		if err != nil {
			return nil, task.Inventory{}, err
		}
		step := m.ChunkMB * task.MB
		var cs []Chunk
		var cur []string
		var curSize, total int64
		flush := func() {
			if len(cur) > 0 {
				cs = append(cs, Chunk{Index: len(cs), Files: cur, Size: curSize})
				cur, curSize = nil, 0
			}
		}
		for _, f := range files {
			total += f.Size
			if len(cur) > 0 && curSize+f.Size > step {
				flush()
			}
			cur = append(cur, f.Rel)
			curSize += f.Size
		}
		flush()
		var largest int64
		for _, c := range cs {
			largest = max(largest, c.Size)
		}
		inv := task.Inventory{Bytes: total, Files: len(files), Chunks: len(cs), LargestChunk: largest}
		return cs, inv, nil
	}
	return nil, task.Inventory{}, fmt.Errorf("unknown split %q", m.Split)
}

type fileEntry struct {
	Rel  string
	Size int64
}

// walkFiles lists regular files under root in a stable order. Symlinks and other special entries are skipped.
func walkFiles(root string) ([]fileEntry, error) {
	var out []fileEntry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, fileEntry{Rel: filepath.ToSlash(rel), Size: info.Size()})
		return nil
	})
	return out, err
}

// Options control a run.
type Options struct {
	Force         bool      // take over a run lock left by a crashed run
	Env           []string  // extra environment for the command
	Log           io.Writer // progress output; nil discards it
	Protect       []string  // protected locations: outputs may never be written inside them
	ScratchBudget int64     // most working space the run may hold at once; required when split is not none
	OutputBudget  int64     // most output bytes allowed in total for this task
}

// Run executes every pending chunk, then the reduce step. It refuses to run if the verdict is infeasible.
func Run(home string, m task.Manifest, chunks []Chunk, v task.Verdict, opt Options) error {
	if !v.Feasible {
		return fmt.Errorf("task %s cannot run on this device: %s", m.ID, strings.Join(v.Blockers, "; "))
	}
	if m.Split != "none" && opt.ScratchBudget <= 0 {
		return fmt.Errorf("task %s needs a scratch budget from policy.json", m.ID)
	}
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	root := filepath.Join(store.TasksDir(home), m.ID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	// Lock first: state.json must only be read or written by the run that holds the lock.
	release, err := acquire(root, opt.Force)
	if err != nil {
		return err
	}
	defer release()
	plan := planHash(chunks)
	if err := checkState(root, m, plan); err != nil {
		return err
	}

	outRoot := filepath.Join(root, "out")
	if m.OutputDir != "" {
		outRoot = filepath.Join(m.OutputDir, m.ID)
		if err := policy.CheckPlacement(home, opt.Protect, m.OutputDir); err != nil {
			return err
		}
	}
	if err := claim(outRoot, m); err != nil {
		return err
	}
	for _, d := range []string{filepath.Join(root, "logs"), filepath.Join(root, "scratch")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	j := &journal{path: filepath.Join(root, "journal.jsonl")}
	done, err := j.doneSet(chunks, outRoot)
	if err != nil {
		return err
	}

	var pending []Chunk
	for _, c := range chunks {
		if !done[c.Index] {
			pending = append(pending, c)
		}
	}
	fmt.Fprintf(opt.Log, "task %s: %d chunks, %d already done, %d to run, %d in parallel\n",
		m.ID, len(chunks), len(done), len(pending), v.Concurrency)

	led := &ledger{scratch: opt.ScratchBudget, shared: m.OutputDir == ""}
	if !led.shared {
		led.outLimit = opt.OutputBudget
	}
	// Outputs kept from an earlier run already hold space. Count them once, before any chunk runs.
	for i := range done {
		n, err := dirSize(filepath.Join(outRoot, chunkName(i)))
		if err != nil {
			return fmt.Errorf("measure existing output of %s: %w", chunkName(i), err)
		}
		led.outTotal += n
	}
	if err := runPending(root, outRoot, m, pending, v, j, opt, led); err != nil {
		_ = writeState(root, m, plan, "failed")
		return err
	}
	// Reduce runs when something changed, or when it has never finished. Re-running it over
	// unchanged outputs would only redo the work.
	if len(m.Reduce) > 0 && (len(pending) > 0 || !j.reduceDone()) {
		if err := runReduce(root, outRoot, m, j, opt); err != nil {
			_ = writeState(root, m, plan, "failed")
			return err
		}
	}
	return writeState(root, m, plan, "complete")
}

// planHash fingerprints the chunk plan: which files or byte range each chunk index covers. The
// journal records chunks by index, so the indexes must mean the same thing on resume.
func planHash(chunks []Chunk) string {
	b, _ := json.Marshal(chunks)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func runPending(root, outRoot string, m task.Manifest, pending []Chunk, v task.Verdict, j *journal, opt Options, led *ledger) error {
	sem := make(chan struct{}, max(v.Concurrency, 1))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	failed := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return firstErr != nil
	}
	for _, c := range pending {
		if failed() {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(c Chunk) {
			defer func() { <-sem; wg.Done() }()
			if err := processChunk(root, outRoot, m, c, j, opt, led); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(c)
	}
	wg.Wait()
	return firstErr
}

func processChunk(root, outRoot string, m task.Manifest, c Chunk, j *journal, opt Options, led *ledger) error {
	name := chunkName(c.Index)
	scratch := filepath.Join(root, "scratch", name)
	out := filepath.Join(outRoot, name)
	// Leftovers from a crashed attempt must go first. If they can't be removed (a surviving child
	// process may still hold files open), running anyway would mix old and new data.
	for _, d := range []string{scratch, out} {
		if err := os.RemoveAll(d); err != nil {
			return fail(j, c.Index, fmt.Errorf("clear leftovers of an earlier attempt: %w", err))
		}
	}

	need := c.Size
	if m.Split == "none" {
		need = 0 // no jm-side input copy; command reads source in place
	}
	if err := led.take(need); err != nil {
		return fail(j, c.Index, err)
	}
	defer led.give(need)

	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(scratch)

	in := filepath.Join(scratch, "in")
	inPath := in
	if err := os.MkdirAll(in, 0o700); err != nil {
		return err
	}
	switch m.Split {
	case "files":
		for _, rel := range c.Files {
			dst := filepath.Join(in, filepath.FromSlash(rel))
			if err := copyFile(filepath.Join(m.Source, filepath.FromSlash(rel)), dst); err != nil {
				return fail(j, c.Index, err)
			}
		}
	case "bytes":
		inPath = filepath.Join(in, "chunk.bin")
		if err := copyRange(m.Source, c.Offset, c.Size, inPath); err != nil {
			return fail(j, c.Index, err)
		}
	case "none":
		inPath = m.Source
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}

	argv := substitute(m.Command, inPath, out, outRoot)
	logf, err := os.Create(filepath.Join(root, "logs", name+".log"))
	if err != nil {
		return err
	}
	defer logf.Close()
	env := append([]string{"JM_TASK_ID=" + m.ID, fmt.Sprintf("JM_CHUNK_INDEX=%d", c.Index)}, opt.Env...)
	start := time.Now()
	res, err := proc.Run(scratch, argv, env, time.Duration(m.TimeoutSec)*time.Second, logf, logCap)
	if err == nil && res.TimedOut {
		err = fmt.Errorf("timed out after %d s", m.TimeoutSec)
	}
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit code %d", res.ExitCode)
	}
	if err == nil {
		if empty, _ := isEmpty(out); empty {
			err = errors.New("command produced no output")
		}
	}
	if err != nil {
		_ = os.RemoveAll(out)
		return fail(j, c.Index, err)
	}

	// Measure only this chunk's own folder (no other goroutine writes there) and add it to the
	// shared running total, so the check can't race sibling chunks or miss a walk error.
	size, err := dirSize(out)
	if err == nil {
		err = led.addOutput(size)
	}
	if err != nil {
		_ = os.RemoveAll(out)
		return fail(j, c.Index, err)
	}
	fmt.Fprintf(opt.Log, "%s done in %.1f s, %d bytes out\n", name, time.Since(start).Seconds(), size)
	if c.Size > 0 && float64(size)/float64(c.Size) > m.OutputRatio*1.25 {
		fmt.Fprintf(opt.Log, "warning: %s output is %.2fx its input, but output_ratio declares %.2f; later chunks may not fit\n",
			name, float64(size)/float64(c.Size), m.OutputRatio)
	}
	return j.append(entry{Index: c.Index, Status: "done", OutBytes: size, Seconds: time.Since(start).Seconds(), At: time.Now().UTC()})
}

func fail(j *journal, index int, err error) error {
	_ = j.append(entry{Index: index, Status: "failed", Error: err.Error(), At: time.Now().UTC()})
	return fmt.Errorf("%s: %w", chunkName(index), err)
}

func runReduce(root, outRoot string, m task.Manifest, j *journal, opt Options) error {
	final := filepath.Join(root, "final")
	if err := os.MkdirAll(final, 0o755); err != nil {
		return err
	}
	// final is this task's own folder; a rerun must not mix with an earlier reduce's files.
	if err := os.RemoveAll(final); err != nil {
		return err
	}
	if err := os.MkdirAll(final, 0o755); err != nil {
		return err
	}
	argv := substitute(m.Reduce, "", final, outRoot)
	logf, err := os.Create(filepath.Join(root, "logs", "reduce.log"))
	if err != nil {
		return err
	}
	defer logf.Close()
	res, err := proc.Run(root, argv, opt.Env, time.Duration(m.TimeoutSec)*time.Second, logf, logCap)
	if err == nil && (res.TimedOut || res.ExitCode != 0) {
		err = fmt.Errorf("reduce failed (exit %d, timed out %v)", res.ExitCode, res.TimedOut)
	}
	if err != nil {
		_ = j.append(entry{Index: -1, Status: "reduce-failed", Error: err.Error(), At: time.Now().UTC()})
		return err
	}
	fmt.Fprintln(opt.Log, "reduce complete")
	return j.append(entry{Index: -1, Status: "reduce-done", At: time.Now().UTC()})
}

// ledger counts the space a run holds: input copies of running chunks, and every output produced so
// far. With no output_dir, outputs live inside the scratch budget, so both are counted against it
// together. With an output_dir, outputs have their own budget. The planner already keeps a run
// within budget on the declared output_ratio; the ledger is what holds when the real ratio is higher.
//
// Limit: a command's output is measured when it exits, so one chunk can overshoot while it runs.
type ledger struct {
	mu       sync.Mutex
	inUse    int64 // input copies of running chunks
	outTotal int64 // outputs of finished chunks
	scratch  int64 // scratch budget; 0 = not enforced (split none without a budget)
	outLimit int64 // separate output budget when not shared; 0 = none
	shared   bool  // outputs count against the scratch budget
}

func (l *ledger) take(n int64) error {
	if n == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.inUse
	if l.shared {
		held += l.outTotal
	}
	if total := held + n; !rules.Admit(held, n, l.scratch) {
		return fmt.Errorf("working space %s would exceed the scratch budget of %s", task.Human(total), task.Human(l.scratch))
	}
	l.inUse += n
	return nil
}

func (l *ledger) give(n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inUse -= n
}

// addOutput records a finished chunk's output and refuses it if the budget is now exceeded.
func (l *ledger) addOutput(n int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := l.outTotal + n
	switch {
	case l.shared && !rules.Admit(l.inUse+l.outTotal, n, l.scratch):
		return fmt.Errorf("outputs reached %s with %s of input copies held, over the scratch budget of %s", task.Human(total), task.Human(l.inUse), task.Human(l.scratch))
	case !l.shared && !rules.Admit(l.outTotal, n, l.outLimit):
		return fmt.Errorf("outputs reached %s, over the output budget of %s", task.Human(total), task.Human(l.outLimit))
	}
	l.outTotal = total
	return nil
}

func substitute(argv []string, in, out, outdir string) []string {
	res := make([]string, len(argv))
	for i, a := range argv {
		a = strings.ReplaceAll(a, "{outdir}", outdir)
		a = strings.ReplaceAll(a, "{out}", out)
		a = strings.ReplaceAll(a, "{in}", in)
		res[i] = a
	}
	return res
}

func chunkName(i int) string {
	return fmt.Sprintf("chunk-%04d", i)
}

type entry struct {
	Index    int       `json:"index"`
	Status   string    `json:"status"`
	OutBytes int64     `json:"out_bytes,omitempty"`
	Seconds  float64   `json:"seconds,omitempty"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

// journal is append-only. The latest entry for a chunk wins, and a chunk counts as done only if its output still exists.
type journal struct {
	mu   sync.Mutex
	path string
}

func (j *journal) append(e entry) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// The leading newline ends any line torn by a crash mid-append, so this entry can't merge into
	// it and be lost. Readers skip blank lines.
	b, _ := json.Marshal(e)
	if _, err := f.Write(append(append([]byte{'\n'}, b...), '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// reduceDone reports whether the latest reduce entry is a success.
func (j *journal) reduceDone() bool {
	b, err := os.ReadFile(j.path)
	if err != nil {
		return false
	}
	done := false
	for _, line := range strings.Split(string(b), "\n") {
		var e entry
		if json.Unmarshal([]byte(line), &e) == nil && e.Index == -1 {
			done = e.Status == "reduce-done"
		}
	}
	return done
}

func (j *journal) doneSet(chunks []Chunk, outRoot string) (map[int]bool, error) {
	last := map[int]string{}
	b, err := os.ReadFile(j.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Index >= 0 {
			last[e.Index] = e.Status
		}
	}
	done := map[int]bool{}
	for _, c := range chunks {
		if last[c.Index] != "done" {
			continue
		}
		if empty, err := isEmpty(filepath.Join(outRoot, chunkName(c.Index))); err == nil && !empty {
			done[c.Index] = true
		}
	}
	return done, nil
}

type state struct {
	ID       string    `json:"id"`
	Manifest string    `json:"manifest_sha256"`
	Plan     string    `json:"plan_sha256,omitempty"`
	Status   string    `json:"status"`
	Updated  time.Time `json:"updated"`
}

// checkState refuses to resume a task whose manifest or chunk plan has changed. A changed manifest
// would mix outputs from two definitions. A changed plan means the source changed (files added,
// removed or resized), so the chunk indexes in the journal no longer cover the same data: resuming
// would skip data or keep stale outputs while reporting success.
func checkState(root string, m task.Manifest, plan string) error {
	p := filepath.Join(root, "state.json")
	b, err := os.ReadFile(p)
	if err == nil {
		var s state
		if err := json.Unmarshal(b, &s); err != nil {
			return fmt.Errorf("%s is damaged (%w); if no run is active, delete it to start the task's bookkeeping again", p, err)
		}
		if s.Manifest != m.Hash() {
			return fmt.Errorf("task %s has a different manifest than the one that created %s; use a new id", m.ID, root)
		}
		if s.Plan != "" && s.Plan != plan {
			return fmt.Errorf("the source of task %s changed since the task started (its chunks no longer cover the same data); restore the source, or run it as a new task id", m.ID)
		}
		if s.Plan == "" { // state written before plans were recorded
			return writeState(root, m, plan, s.Status)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return writeState(root, m, plan, "running")
}

func writeState(root string, m task.Manifest, plan, status string) error {
	return writeJSON(filepath.Join(root, "state.json"), state{ID: m.ID, Manifest: m.Hash(), Plan: plan, Status: status, Updated: time.Now().UTC()})
}

type owner struct {
	Task     string `json:"task"`
	Manifest string `json:"manifest_sha256"`
}

// claim makes dir a folder this task owns. An empty folder is claimed. A folder with files of its
// own, or one owned by another task, is refused, so the runner never writes into or cleans up
// anyone else's files.
func claim(dir string, m task.Manifest) error {
	marker := filepath.Join(dir, "owner.json")
	b, err := os.ReadFile(marker)
	if err == nil {
		var o owner
		if json.Unmarshal(b, &o) != nil || o.Task != m.ID {
			return fmt.Errorf("%s belongs to another task; choose a different output_dir", dir)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s already has files JunkMaxxer did not create; refusing to write into it", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return writeJSON(marker, owner{Task: m.ID, Manifest: m.Hash()})
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteFileAtomic(path, b, 0o600)
}

// acquire marks the task as running. A crashed run leaves the lock behind; Force takes it over.
func acquire(root string, force bool) (func(), error) {
	p := filepath.Join(root, "run.lock")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) && force {
		_ = os.Remove(p)
		f, err = os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	}
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("task is already running, or a run crashed; if nothing is running, rerun with -force")
		}
		return nil, err
	}
	fmt.Fprintf(f, "%d\n", os.Getpid())
	f.Close()
	return func() { _ = os.Remove(p) }, nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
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

func copyRange(src string, off, n int64, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	// SectionReader reads a fixed window; it avoids seeking shared state and keeps the copy bounded.
	r := io.NewSectionReader(in, off, n)
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func isEmpty(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true, err
	}
	return len(entries) == 0, nil
}

func dirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}
