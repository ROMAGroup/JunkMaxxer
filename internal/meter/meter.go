// Package meter runs one build/test command and measures it: wall-clock time, CPU time, and exit
// status. Output streams to a log file on disk and only the last lines stay in memory.
//
// Why log-to-file plus tail: verbose build/test output is data movement with no value on a weak
// machine. Holding it in memory grows the working set. Sending it to an agent's context costs
// tokens and round trips. The full log stays on disk for when it's needed, and the agent reads the
// tail first.
//
// Portable by design (no OS-specific code). CPU time comes from os.ProcessState.UserTime and
// SystemTime. Whether that includes grandchild processes depends on the OS: Unix-like systems
// include descendants the child waited for, Windows counts only the direct process. Diagnose says
// so rather than guessing.
package meter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// DefaultLogCap bounds the log file so runaway output can't fill a small disk.
const DefaultLogCap int64 = 64 << 20

// Options for one measured run.
type Options struct {
	Dir       string        // working directory ("" = current)
	Env       []string      // appended to os.Environ()
	LogPath   string        // where full output goes; required
	LogCap    int64         // max bytes written to the log (0 = DefaultLogCap)
	TailLines int           // lines kept in memory for display (0 = 40)
	Timeout   time.Duration // 0 = none
	Echo      io.Writer     // optional live copy of output (nil = quiet)
}

// Result is one measured run.
type Result struct {
	Argv         []string  `json:"argv"`
	Dir          string    `json:"dir"`
	Start        time.Time `json:"start"`
	WallSec      float64   `json:"wall_sec"`
	UserSec      float64   `json:"user_sec"`
	SysSec       float64   `json:"sys_sec"`
	CPUPerWall   float64   `json:"cpu_per_wall"` // (user+sys)/wall: average cores kept busy
	ExitCode     int       `json:"exit_code"`
	TimedOut     bool      `json:"timed_out,omitempty"`
	LeftChildren bool      `json:"left_children,omitempty"` // exited, but a child kept its output open
	LogPath      string    `json:"log_path"`
	LogBytes     int64     `json:"log_bytes"`
	LogTruncated bool      `json:"log_truncated,omitempty"`
	Tail         []string  `json:"tail"`
}

// leftDelay is how long a child that a command left behind may keep the output open before Run
// stops reading it.
const leftDelay = 5 * time.Second

// Run executes argv and measures it. A non-zero exit is reported in Result, not as an error; the
// error is for failures to start or to write the log.
func Run(argv []string, opt Options) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("no command given")
	}
	if opt.LogPath == "" {
		return Result{}, errors.New("log path required")
	}
	if opt.LogCap <= 0 {
		opt.LogCap = DefaultLogCap
	}
	if opt.TailLines <= 0 {
		opt.TailLines = 40
	}
	if err := os.MkdirAll(filepath.Dir(opt.LogPath), 0o755); err != nil {
		return Result{}, err
	}
	f, err := os.Create(opt.LogPath)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()

	ctx := context.Background()
	if opt.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opt.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = opt.Dir
	cmd.Env = append(os.Environ(), opt.Env...)
	cmd.Stdin = nil
	sink := &sink{file: f, left: opt.LogCap, tail: newTail(opt.TailLines), echo: opt.Echo}
	// A pipe of our own, not one that exec copies: Wait then returns when the command exits, not
	// when the last child it left behind lets go of the output, and the wall time is the command's.
	pr, pw, err := os.Pipe()
	if err != nil {
		return Result{}, err
	}
	cmd.Stdout, cmd.Stderr = pw, pw

	dir := opt.Dir
	if dir == "" {
		dir, _ = os.Getwd()
	}
	res := Result{Argv: argv, Dir: dir, LogPath: opt.LogPath, Start: time.Now()}
	runErr := cmd.Start()
	pw.Close()
	copied := make(chan struct{})
	go func() {
		io.Copy(sink, pr)
		close(copied)
	}()
	if runErr == nil {
		runErr = cmd.Wait()
	}
	res.WallSec = time.Since(res.Start).Seconds()
	timedOut := ctx.Err() == context.DeadlineExceeded // later, the command had already ended
	select {
	case <-copied:
	case <-time.After(leftDelay):
		res.LeftChildren = !timedOut
	}
	pr.Close()
	<-copied
	if cmd.ProcessState != nil {
		res.UserSec = cmd.ProcessState.UserTime().Seconds()
		res.SysSec = cmd.ProcessState.SystemTime().Seconds()
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	if res.WallSec > 0 {
		res.CPUPerWall = (res.UserSec + res.SysSec) / res.WallSec
	}
	res.LogBytes, res.LogTruncated = sink.written, sink.truncated
	res.Tail = sink.tail.lines()
	var exitErr *exec.ExitError
	switch {
	case timedOut:
		res.TimedOut, res.ExitCode = true, -1
	case errors.As(runErr, &exitErr):
		// non-zero exit: reported in ExitCode
	case runErr != nil:
		return res, runErr
	}
	if sink.err != nil {
		return res, fmt.Errorf("write log: %w", sink.err)
	}
	return res, nil
}

// Diagnose turns a measurement into root-cause hints. It names what the numbers can and cannot
// show; it never claims a cause the measurement doesn't support.
func Diagnose(r Result, jobs, cpus int) []string {
	var d []string
	if r.TimedOut {
		d = append(d, "timed out: the command was killed; child processes it started may still be running")
	} else if r.ExitCode != 0 {
		d = append(d, fmt.Sprintf("command failed (exit %d): read the tail, then the full log at %s", r.ExitCode, r.LogPath))
	}
	if r.LeftChildren {
		d = append(d, "the command exited but left a child process holding its output (a daemon or watcher). That process is still resident and using RAM: see jm cache, or rerun with -lean")
	}
	if r.LogTruncated {
		d = append(d, "log hit its size cap and was truncated: output volume itself is load on a slow disk; reduce verbosity")
	}
	if r.WallSec < 1 {
		return append(d, "under 1s of wall time: too short to diagnose; measure a longer workload or repeat with jm bench")
	}
	ceiling := float64(max(min(jobs, cpus), 1))
	switch u := r.CPUPerWall; {
	case u >= 0.8*ceiling:
		d = append(d, fmt.Sprintf("compute-bound at the allowed parallelism (%.2f of %.0f core(s) busy). More jobs help only if the RAM budget allows them; otherwise do less work (targeted tests, incremental builds, warm caches).", u, ceiling))
	case u < 0.3:
		d = append(d, fmt.Sprintf("CPU mostly idle (%.2f core(s) busy on average). Either the command waited on data (disk I/O, network, swap/pagefile), or the work ran in grandchild processes this OS doesn't attribute to it (Windows counts only the direct process). Confirm with the counters in WORKSTATION_PLAYBOOK.md before acting.", u))
	default:
		d = append(d, fmt.Sprintf("mixed: %.2f of %.0f allowed core(s) busy on average. Part of the time went to waiting (I/O, network, serial steps). Compare against a run with other jobs settings in jm bench.", u, ceiling))
	}
	return d
}

// sink writes output to the log (capped), keeps the tail, and optionally echoes.
type sink struct {
	file      io.Writer
	left      int64
	written   int64
	truncated bool
	tail      *tail
	echo      io.Writer
	err       error
}

// Write is called by one goroutine: Stdout and Stderr share one pipe.
func (s *sink) Write(p []byte) (int, error) {
	s.tail.write(p)
	if s.echo != nil {
		s.echo.Write(p)
	}
	k := min(int64(len(p)), max(s.left, 0))
	if k < int64(len(p)) {
		s.truncated = true
	}
	if k > 0 && s.err == nil {
		n, err := s.file.Write(p[:k])
		s.written += int64(n)
		s.left -= int64(n)
		if err != nil {
			s.err = err
		}
	}
	return len(p), nil // never block the child on log trouble
}

// tail keeps the last n complete lines plus any partial line, bounded in memory.
type tail struct {
	n       int
	ring    []string
	next    int
	full    bool
	partial []byte
}

const maxLineBytes = 4096 // a single huge line can't blow up memory

func newTail(n int) *tail { return &tail{n: n, ring: make([]string, n)} }

func (t *tail) write(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			t.appendPartial(p)
			return
		}
		t.appendPartial(p[:i])
		t.push(string(bytes.TrimRight(t.partial, "\r")))
		t.partial = t.partial[:0]
		p = p[i+1:]
	}
}

func (t *tail) appendPartial(p []byte) {
	if room := maxLineBytes - len(t.partial); room > 0 {
		t.partial = append(t.partial, p[:min(len(p), room)]...)
	}
}

func (t *tail) push(s string) {
	t.ring[t.next] = s
	t.next = (t.next + 1) % t.n
	if t.next == 0 {
		t.full = true
	}
}

func (t *tail) lines() []string {
	var out []string
	if t.full {
		out = append(out, t.ring[t.next:]...)
	}
	out = append(out, t.ring[:t.next]...)
	if len(t.partial) > 0 {
		out = append(out, string(t.partial))
		if len(out) > t.n {
			out = out[len(out)-t.n:]
		}
	}
	return out
}
