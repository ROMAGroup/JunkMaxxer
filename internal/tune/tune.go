// Package tune finds the job count that actually runs one workload fastest on this machine, and
// remembers it.
//
// The RAM-budget rule (jobs = budget / per-job RAM) is a safe guess, and a guess can be far off: on
// the development box it picked 2 jobs for `go test` where 12 ran 3.2x faster. A sweep replaces the
// guess with a measurement (directive rule 1). It tries job counts in rising order and stops as
// soon as more jobs stop helping, so it never pushes further into memory pressure than it needs to
// see the turn.
package tune

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"junkmaxxer/internal/store"
)

// Trial is one job count's measured time.
type Trial struct {
	Jobs    int     `json:"jobs"`
	WallSec float64 `json:"wall_sec"`
	Runs    int     `json:"runs"`
	Failed  bool    `json:"failed,omitempty"` // a run exited non-zero or timed out
}

// Profile is the saved result of a sweep.
type Profile struct {
	Name      string    `json:"name"`
	Argv      []string  `json:"argv"`
	Jobs      int       `json:"jobs"`
	WallSec   float64   `json:"wall_sec"`
	PerJobMB  int64     `json:"per_job_mb"`
	CPUs      int       `json:"cpus"`
	Trials    []Trial   `json:"trials"`
	Time      time.Time `json:"time"`
	Directive string    `json:"directive_sha256"`
	StoppedOn string    `json:"stopped_on"`
}

// Candidates returns the job counts to try, rising: powers of two up to limit, then limit itself.
func Candidates(limit int) []int {
	var out []int
	for j := 1; j < limit; j *= 2 {
		out = append(out, j)
	}
	return append(out, max(limit, 1))
}

// worse is how much slower than the best a trial must be to count as "more jobs stopped helping".
// Below it, differences are within what run-to-run noise produces.
const worse = 1.10

// Sweep runs measure for each candidate in order and returns the trials and why it stopped.
// measure returns the wall time for a job count, and ok=false if the command failed or timed out.
// The sweep stops at a failure (more jobs made the workload fall over), or once two candidates in a
// row are clearly slower than the best so far (the turn has been passed).
func Sweep(candidates []int, measure func(jobs int, bestSoFar float64) (wall float64, ok bool, err error)) ([]Trial, string, error) {
	var trials []Trial
	best, slower := 0.0, 0
	for _, j := range candidates {
		wall, ok, err := measure(j, best)
		if err != nil {
			return trials, "", err
		}
		trials = append(trials, Trial{Jobs: j, WallSec: wall, Failed: !ok})
		if !ok {
			return trials, fmt.Sprintf("%d jobs failed or ran out of time: more jobs than the machine can carry for this workload", j), nil
		}
		switch {
		case best == 0 || wall < best:
			best, slower = wall, 0
		case wall > best*worse:
			slower++
			if slower == 2 {
				return trials, fmt.Sprintf("%d jobs was the second count in a row clearly slower than the best", j), nil
			}
		default: // about as fast as the best: the turn is not here yet
			slower = 0
		}
	}
	return trials, "every candidate up to the limit was tried", nil
}

// Best picks the fastest successful trial. Among trials within noise of the fastest it prefers
// fewer jobs: the same speed for less RAM and less heat.
func Best(trials []Trial) (Trial, bool) {
	ok := slices.DeleteFunc(slices.Clone(trials), func(t Trial) bool { return t.Failed })
	if len(ok) == 0 {
		return Trial{}, false
	}
	fastest := slices.MinFunc(ok, func(a, b Trial) int {
		if a.WallSec < b.WallSec {
			return -1
		}
		return 1
	})
	for _, t := range ok { // rising job order
		if t.WallSec <= fastest.WallSec*1.03 {
			return t, true
		}
	}
	return fastest, true
}

func path(home, name string) (string, error) {
	if !store.ValidName(name) {
		return "", fmt.Errorf("invalid profile name %q (letters, digits, _ and -; up to 64)", name)
	}
	return filepath.Join(home, "tune", name+".json"), nil
}

// Save writes a profile.
func Save(home string, p Profile) error {
	file, err := path(home, p.Name)
	if err != nil {
		return err
	}
	if p.Jobs < 1 {
		return errors.New("a profile needs at least 1 job")
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return store.WriteFileAtomic(file, append(b, '\n'), 0o600)
}

// Load reads a profile.
func Load(home, name string) (Profile, error) {
	var p Profile
	file, err := path(home, name)
	if err != nil {
		return p, err
	}
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return p, fmt.Errorf("no tune profile %q (create it with jm tune -name %s -- <command>)", name, name)
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("profile %s is damaged: %w", file, err)
	}
	if p.Jobs < 1 {
		return p, fmt.Errorf("profile %s has no job count", file)
	}
	return p, nil
}
