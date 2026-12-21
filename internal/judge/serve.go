package judge

import (
	"context"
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
	"time"
	"unicode/utf8"

	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/meter"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/store"
)

// Judge is the side that holds the key.
type Judge struct {
	Home  string
	Spool string
	// Sandbox is where judged commands run. nil means: as the home is configured.
	Sandbox *sandbox.Sandbox
	// LookPath finds the proof tools for a check. nil means the real PATH. Tests replace it.
	LookPath func(string) (string, error)
	// LabRun times one command for a lab-try. nil means: through the sandbox. Tests replace it.
	LabRun lab.Runner
	Now    func() time.Time

	remove func(string) error // removes an answered request; tests make it fail
}

// ErrBusy means another judge process of this home is at work. Two at once would time their
// workloads against each other.
var ErrBusy = errors.New("another judge of this JM_HOME is running; one request is judged at a time")

// ProcessOne judges the oldest waiting request of a home's spool, if there is one.
func ProcessOne(home, spool string) (Result, bool, error) {
	return Judge{Home: home, Spool: spool}.ProcessOne(context.Background())
}

// ProcessOne judges the oldest waiting request. It reports whether there was one. The error is
// for trouble of the judge's own (the spool cannot be read, a result cannot be written); a bad
// request is not an error, it is a request that gets a refusal for an answer.
func (j Judge) ProcessOne(ctx context.Context) (Result, bool, error) {
	if j.Now == nil {
		j.Now = time.Now
	}
	if j.remove == nil {
		// Whatever sits under a request's name goes, a planted folder included. A link is
		// removed as a link; nothing is followed out of the spool.
		j.remove = os.RemoveAll
	}
	if err := Ensure(j.Home, j.Spool); err != nil {
		return Result{}, false, err
	}
	unlock, err := lock(j.Home)
	if err != nil {
		return Result{}, false, err
	}
	defer unlock()
	key, err := store.Key(j.Home)
	if err != nil {
		return Result{}, false, err
	}
	names, err := listRequests(j.Spool)
	if err != nil {
		return Result{}, false, err
	}
	// Beyond the cap the newest are refused, so a flood cannot queue hours of work.
	for len(names) > MaxPending {
		last := names[len(names)-1]
		names = names[:len(names)-1]
		if _, _, err := j.answer(ctx, key, last, fmt.Sprintf("more than %d requests are waiting; this one was not judged", MaxPending)); err != nil {
			return Result{}, false, err
		}
	}
	for _, name := range names {
		res, handled, err := j.answer(ctx, key, name, "")
		if err != nil || handled {
			return res, handled, err
		}
	}
	return Result{}, false, nil
}

// Serve judges requests as they arrive until ctx ends. report is told about every answer and
// every error of the judge's own.
func (j Judge) Serve(ctx context.Context, poll time.Duration, report func(Result, error)) error {
	if poll <= 0 {
		poll = 2 * time.Second
	}
	for {
		res, handled, err := j.ProcessOne(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if (err != nil || handled) && report != nil {
			report(res, err)
		}
		if handled && err == nil {
			continue // more may be waiting
		}
		// Idle, or in trouble: wait before looking again. Trouble is never retried in a tight loop.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// answer deals with one request file: refuse (when refuse is set), or read, validate and judge
// it; write the signed result; remove the request. handled is false when the file turned out
// not to be there any more.
func (j Judge) answer(ctx context.Context, key []byte, name, refuse string) (res Result, handled bool, err error) {
	reqPath := filepath.Join(requestsDir(j.Spool), name+".json")
	id := name
	if !store.ValidName(name) {
		// The answer still needs a safe file name of its own.
		h := sha256.Sum256([]byte(name))
		id = "rejected-" + hex.EncodeToString(h[:8])
		if refuse == "" {
			refuse = "the request's file name is not a valid id (letters, digits, _ and -, at most 64)"
		}
	}
	resPath := ResultPath(j.Spool, id)
	if _, err := os.Lstat(resPath); err == nil {
		// Answered already: a reused id, or a request that could not be removed last time.
		// Results are written once, and nothing is judged twice.
		if j.remove(reqPath) != nil {
			// It cannot be removed (it belongs to someone else, say). Step over it: reporting it
			// as dealt with would have the judge come straight back to it, for ever.
			return Result{}, false, nil
		}
		return Result{ID: id, Error: "a result for this id exists already; the request was dropped"}, true, nil
	}
	raw, why, err := readRequest(reqPath)
	if errors.Is(err, fs.ErrNotExist) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	res = Result{ID: id, Time: j.Now().UTC()}
	if raw != nil {
		res.RequestSHA = Digest(raw)
	}
	var req Request
	dir := ""
	switch {
	case why != "":
	case !utf8.Valid(raw):
		why = "the request is not UTF-8 text"
	default:
		res.Request = string(raw)
		if req, why = parse(raw); why == "" {
			protect, perr := j.protect()
			if perr != nil {
				return Result{}, false, perr
			}
			dir, why = validate(j.Home, protect, name, req)
		}
	}
	if refuse != "" {
		why = refuse
	}
	if why != "" {
		res.Error = why
	} else {
		j.judge(ctx, &res, req, dir)
		if ctx.Err() != nil {
			// Interrupted: commands were killed part-way, so whatever came back is not a
			// verdict. The request stays for the next start.
			return Result{}, false, ctx.Err()
		}
	}
	res.Error = scrub(j.Home, res.Error)
	if res.MAC, err = sign(key, res); err != nil {
		return res, false, err
	}
	b, err := json.MarshalIndent(res, "", " ")
	if err != nil {
		return res, false, err
	}
	// World-readable on purpose: the client may be another OS user.
	if err := store.WriteFileAtomic(resPath, append(b, '\n'), 0o644); err != nil {
		return res, false, err
	}
	// If this fails (the file belongs to someone else), the result above keeps the request
	// from ever being judged again.
	_ = j.remove(reqPath)
	return res, true, nil
}

func (j Judge) protect() ([]string, error) {
	p, err := policy.Load(j.Home)
	switch {
	case err == nil:
		return p.Protect, nil
	case errors.Is(err, policy.ErrMissing):
		return nil, nil
	}
	// A policy that exists but cannot be read may list folders that must not be touched.
	return nil, err
}

// judge runs a validated request and fills in the verdict, or the reason there is none.
func (j Judge) judge(ctx context.Context, res *Result, req Request, dir string) {
	defer func() {
		if p := recover(); p != nil {
			res.Check, res.LabTry, res.Verdict = nil, nil, ""
			res.Error = fmt.Sprintf("the judge failed while judging this request: %v", p)
		}
	}()
	sb := j.Sandbox
	if sb == nil {
		s, err := sandbox.Open(j.Home)
		if err != nil {
			res.Error = "the judge's sandbox settings cannot be read, so nothing was run: " + err.Error()
			return
		}
		sb = &s
	}
	res.Sandbox = sb.Describe()
	switch req.Kind {
	case KindCheck:
		rec, _, err := gate.Run(ctx, gate.Options{Home: j.Home, Root: dir, LookPath: j.LookPath, Sandbox: sb})
		if err != nil {
			res.Error = "the check could not be run: " + err.Error()
			return
		}
		res.Check, res.Verdict = &rec, rec.Verdict
	case KindLabTry:
		t, err := lab.Load(j.Home, req.Target)
		if err != nil {
			res.Error = err.Error()
			return
		}
		l := lab.New(j.Home)
		switch {
		case j.LabRun != nil:
			l.Run = j.LabRun
		case sb.Contained():
			l.Run = LabRunner(*sb)
		}
		if sb.Contained() {
			// The lab reuses recent baseline timings, and its record of them does not say where
			// they were made. A baseline timed directly would be compared with a variant that
			// pays a container start on every run, and the reverse after this experiment. So a
			// contained experiment starts from no remembered baseline and leaves none behind:
			// more runs, but both sides are always timed the same way.
			forgetBaseline(j.Home, req.Target)
			defer forgetBaseline(j.Home, req.Target)
		}
		r, err := l.Try(t, lab.Variant{Label: req.Label, Dir: dir, Env: req.Env, By: "judge"})
		if err != nil {
			res.Error = "the experiment could not be run: " + err.Error()
			return
		}
		res.LabTry, res.Verdict = &r, r.Decision.Verdict
	}
}

// forgetBaseline removes the lab's reusable baseline timings of a target (see judge above). The
// file is the lab's own; if the lab comes to record where a baseline was timed, this can go.
func forgetBaseline(home, target string) {
	if store.ValidName(target) {
		_ = os.Remove(filepath.Join(home, "lab", target, "baseline.json"))
	}
}

// scrub keeps the home's location out of a message that goes back to the client. Best effort:
// it knows the spellings of the home that this process uses.
func scrub(home, msg string) string {
	if msg == "" || home == "" {
		return msg
	}
	spellings := []string{home, filepath.ToSlash(home)}
	if r, err := store.Resolve(home); err == nil {
		spellings = append(spellings, r, filepath.ToSlash(r))
	}
	for _, s := range spellings {
		for i := indexFold(msg, s); i >= 0; i = indexFold(msg, s) {
			msg = msg[:i] + "JM_HOME" + msg[i+len(s):]
		}
	}
	return msg
}

func indexFold(s, sub string) int {
	if sub == "" {
		return -1
	}
	return strings.Index(strings.ToLower(s), strings.ToLower(sub))
}

// LabRunner returns a runner for internal/lab that executes through a sandbox:
//
//	l := lab.New(home)
//	l.Run = judge.LabRunner(sb)
//
// In mode none it behaves as lab.RealRunner does. In container mode each command runs in a
// container that sees one folder, the one the lab runs it in (the baseline's or the variant's),
// read-write because build commands write there. Three things follow, and JUDGE.md says more:
// wall time includes the container's start, on both sides alike; cpu_per_wall is the engine
// client's, not the workload's, so it reads near zero and a profile's "waiting" finding means
// nothing; and build outputs left in a folder are the image's, not this machine's.
func LabRunner(sb sandbox.Sandbox) lab.Runner {
	return func(argv []string, dir string, env []string, timeout time.Duration) (lab.Sample, error) {
		c, err := sb.Command(sandbox.Spec{Argv: argv, Dir: dir, Env: env, Mounts: []sandbox.Mount{{Host: dir}}})
		if err != nil {
			return lab.Sample{}, err
		}
		id, err := store.RandHex(6)
		if err != nil {
			return lab.Sample{}, err
		}
		logPath := filepath.Join(os.TempDir(), "junkmaxxer-logs", "lab-"+id+".log")
		defer os.Remove(logPath) // the lab keeps numbers, not logs
		r, err := meter.Run(c.Argv, meter.Options{Dir: c.Dir, Env: c.Env, LogPath: logPath, Timeout: timeout})
		if r.TimedOut {
			c.Kill() // stopping the engine's client does not stop the container
		}
		if err != nil {
			return lab.Sample{}, err
		}
		s := lab.Sample{WallSec: r.WallSec, CPUPerWall: r.CPUPerWall, ExitCode: r.ExitCode, TimedOut: r.TimedOut, LogBytes: r.LogBytes}
		if f, err := os.Open(logPath); err == nil {
			h := sha256.New()
			_, _ = io.Copy(h, f)
			f.Close()
			s.OutputSHA = hex.EncodeToString(h.Sum(nil))
		}
		return s, nil
	}
}

// --- one judge at a time ---

const (
	lockBeat  = 5 * time.Second
	lockStale = 45 * time.Second
)

// lock takes the home's judge lock, or returns ErrBusy. The lock lives in JM_HOME, where no
// client can remove it. Its holder touches it every few seconds; a lock nobody has touched for
// a while belonged to a judge that died, and is taken over.
func lock(home string) (unlock func(), err error) {
	dir := filepath.Join(home, "judge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "lock")
	token, err := store.RandHex(8)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.WriteString(token)
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				os.Remove(path)
				return nil, werr
			}
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		st, serr := os.Stat(path)
		if attempt > 0 || (serr == nil && time.Since(st.ModTime()) < lockStale) {
			return nil, ErrBusy
		}
		// Stale. Move it aside under a name of our own first, so that of two judges that both
		// see it stale only one gets to create the new lock unopposed.
		aside := path + ".stale-" + token
		if os.Rename(path, aside) == nil {
			os.Remove(aside)
		}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(lockBeat)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-tick.C:
				_ = os.Chtimes(path, now, now)
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		if b, err := os.ReadFile(path); err == nil && string(b) == token {
			os.Remove(path)
		}
	}, nil
}
