package judge

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/store"
)

// Lab returns the lab for this home, running its commands the way sandbox.json says: directly, or
// in containers. Every entry point that runs lab experiments (the CLI, the MCP tools, the judge)
// gets its lab here, so there is one answer to "where does judged code run".
func Lab(home string) (lab.Lab, error) {
	l := lab.New(home)
	sb, err := sandbox.Open(home)
	if err != nil {
		return l, err
	}
	Contain(&l, sb)
	return l, nil
}

// Contain switches a lab to container sessions when the sandbox is in container mode.
func Contain(l *lab.Lab, sb sandbox.Sandbox) {
	if !sb.Contained() {
		return
	}
	l.Run, l.Done = LabSessions(sb)
	l.Where = "container " + sb.Config.Image + " (one per folder, exec overhead subtracted)"
}

type labSession struct {
	se       *sandbox.Session
	overhead float64 // seconds an exec of nothing costs in this session
}

// LabSessions returns a lab runner that keeps one container per folder for the length of an
// experiment and runs every command in it with exec, and the function that ends those containers.
//
// Two things make its timings comparable with direct runs. The container starts once, not per
// run. And what an exec itself costs is measured when the session starts (the fastest of five
// runs of `true`) and subtracted from every timing, so a fixed cost is not folded into both
// sides, where it would shrink the ratio between them. If the image has no `true`, nothing is
// subtracted. cpu_per_wall is still the engine client's, not the workload's.
func LabSessions(sb sandbox.Sandbox) (run lab.Runner, done func()) {
	var mu sync.Mutex
	sessions := map[string]*labSession{}
	timed := func(c sandbox.Cmd, timeout time.Duration) (meter.Result, string, error) {
		id, err := store.RandHex(6)
		if err != nil {
			return meter.Result{}, "", err
		}
		logPath := filepath.Join(os.TempDir(), "junkmaxxer-logs", "lab-"+id+".log")
		defer os.Remove(logPath) // the lab keeps numbers, not logs
		r, err := meter.Run(c.Argv, meter.Options{Dir: c.Dir, Env: c.Env, LogPath: logPath, Timeout: timeout})
		if err != nil {
			return r, "", err
		}
		sum := ""
		if f, err := os.Open(logPath); err == nil {
			h := sha256.New()
			_, _ = io.Copy(h, f)
			f.Close()
			sum = hex.EncodeToString(h.Sum(nil))
		}
		return r, sum, nil
	}
	open := func(dir string) (*labSession, error) {
		if s := sessions[dir]; s != nil {
			return s, nil
		}
		se, err := sb.Start([]sandbox.Mount{{Host: dir}}, dir)
		if err != nil {
			return nil, err
		}
		s := &labSession{se: se}
		if c, err := se.Exec([]string{"true"}, dir, nil); err == nil {
			best := -1.0
			for range 5 {
				r, _, err := timed(c, time.Minute)
				if err != nil || r.ExitCode != 0 || r.TimedOut {
					best = -1
					break
				}
				if best < 0 || r.WallSec < best {
					best = r.WallSec
				}
			}
			if best > 0 {
				s.overhead = best
			}
		}
		sessions[dir] = s
		return s, nil
	}
	run = func(argv []string, dir string, env []string, timeout time.Duration) (lab.Sample, error) {
		mu.Lock()
		defer mu.Unlock()
		s, err := open(dir)
		if err != nil {
			return lab.Sample{}, err
		}
		c, err := s.se.Exec(argv, dir, env)
		if err != nil {
			return lab.Sample{}, err
		}
		r, sum, err := timed(c, timeout)
		if r.TimedOut {
			// Stopping the engine's client does not stop what it started: end the session.
			s.se.Close()
			delete(sessions, dir)
		}
		if err != nil {
			return lab.Sample{}, err
		}
		return lab.Sample{WallSec: max(r.WallSec-s.overhead, 0.001), CPUPerWall: r.CPUPerWall, ExitCode: r.ExitCode,
			TimedOut: r.TimedOut, LogBytes: r.LogBytes, OutputSHA: sum}, nil
	}
	done = func() {
		mu.Lock()
		defer mu.Unlock()
		for dir, s := range sessions {
			s.se.Close()
			delete(sessions, dir)
		}
	}
	return run, done
}
