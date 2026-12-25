package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/govern"
	"junkmaxxer/internal/link"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
)

// Device is the receiving end. The background service runs it.
type Device struct {
	Home    string
	Name    string
	Version string
	Port    int                                  // 0 is Port
	JM      string                               // the installed jm, which an update runs
	Log     func(format string, args ...any)     // may be nil
	Pause   func(context.Context, time.Duration) // nil waits for real

	// Elevated tells whether the service has more rights than the permission covers.
	Elevated func() bool

	last  atomic.Int64 // when there last was work, in nanoseconds since start
	start time.Time
	named time.Time // when the computer's name was last looked up
	files sync.Mutex
}

const dialWait = 3 * time.Second

// Serve looks for the computer until ctx ends, and does what it asks. It returns when all of that
// has stopped.
func (d *Device) Serve(ctx context.Context) {
	d.start = time.Now()
	d.last.Store(-int64(time.Hour)) // starts at the idle pace
	if d.Pause == nil {
		d.Pause = func(ctx context.Context, t time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(t):
			}
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 4) // commands of the computer that run at the same time
	var asked time.Time             // when the rights of this service were last looked at
	barred := false
	for ctx.Err() == nil {
		l, ok, _ := Allowed(d.Home)
		// Asked only where it matters, since it starts a program on some systems. A yes is asked
		// again after a while: it also means that a busy computer gave no answer.
		if ok && (asked.IsZero() || barred && time.Since(asked) > 5*time.Minute) {
			was := barred
			if barred = d.Elevated != nil && d.Elevated(); barred && !was {
				d.logf("remote: not available, because this service has administrator rights, or it cannot be told whether it has; it is again after a normal sign-in")
			}
			asked = time.Now()
		}
		if ok && !barred {
			select {
			case slots <- struct{}{}:
				if c := d.callOr(ctx, l); c != nil {
					d.worked()
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer func() { <-slots }()
						d.session(ctx, c, pairOf(l.Key))
						d.worked()
					}()
				} else {
					<-slots
				}
			default:
			}
		}
		idle := time.Since(d.start) - time.Duration(d.last.Load())
		if len(slots) > 0 { // a long command counts as work all the way through
			idle = 0
		}
		d.Pause(ctx, time.Duration(rules.RemotePause(int64(idle.Seconds())))*time.Second)
	}
}

func (d *Device) worked() { d.last.Store(int64(time.Since(d.start))) }

func (d *Device) logf(format string, args ...any) {
	if d.Log != nil {
		d.Log(format, args...)
	}
}

// call tries the computer's known addresses at once, and its name when none of them answers.
func (d *Device) call(ctx context.Context, l deploy.Link) *link.Conn {
	port := d.Port
	if port == 0 {
		port = Port
	}
	var ips []string
	add := func(s string) {
		ip := net.ParseIP(s)
		if ip == nil || !near(ip) || len(ips) >= 6 {
			return
		}
		for _, have := range ips {
			if have == ip.String() {
				return
			}
		}
		ips = append(ips, ip.String())
	}
	if h, _, err := net.SplitHostPort(l.Addr); err == nil {
		add(h)
	}
	for _, a := range loadHosts(d.Home) {
		add(a)
	}
	if c := dialAny(ips, port, l); c != nil {
		return c
	}
	if l.Host == "" || ctx.Err() != nil || !d.named.IsZero() && time.Since(d.named) < time.Minute {
		return nil
	}
	d.named = time.Now()
	ips = nil
	rctx, cancel := context.WithTimeout(ctx, dialWait)
	defer cancel()
	for _, n := range []string{l.Host, l.Host + ".local"} {
		found, _ := net.DefaultResolver.LookupHost(rctx, n)
		for _, a := range found {
			add(a)
		}
	}
	return dialAny(ips, port, l)
}

// callOr does not make the end of the service wait for a call that nobody answers.
func (d *Device) callOr(ctx context.Context, l deploy.Link) *link.Conn {
	got := make(chan *link.Conn, 1)
	go func() { got <- d.call(ctx, l) }()
	select {
	case c := <-got:
		return c
	case <-ctx.Done():
		go func() {
			if c := <-got; c != nil {
				c.Close()
			}
		}()
		return nil
	}
}

func dialAny(ips []string, port int, l deploy.Link) *link.Conn {
	got := make(chan *link.Conn, len(ips))
	for _, ip := range ips {
		go func() {
			c, err := link.Dial(net.JoinHostPort(ip, strconv.Itoa(port)), dialWait, l.Device, l.Key)
			if err != nil {
				c = nil
			}
			got <- c
		}()
	}
	for i := range ips {
		if c := <-got; c != nil {
			go func() { // one connection is enough
				for range len(ips) - i - 1 {
					if extra := <-got; extra != nil {
						extra.Close()
					}
				}
			}()
			return c
		}
	}
	return nil
}

func hostsPath(home string) string { return filepath.Join(dir(home), "hosts.json") }

func loadHosts(home string) (out []string) {
	if b, err := os.ReadFile(hostsPath(home)); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func (d *Device) learn(hosts []string) {
	var ok []string
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil && near(ip) && len(ok) < 4 {
			ok = append(ok, ip.String())
		}
	}
	if len(ok) == 0 || strings.Join(ok, " ") == strings.Join(loadHosts(d.Home), " ") {
		return
	}
	if b, err := json.Marshal(ok); err == nil && os.MkdirAll(dir(d.Home), 0o700) == nil {
		_ = store.WriteFileAtomic(hostsPath(d.Home), b, 0o600)
	}
}

type frame struct {
	kind byte
	b    []byte
}

// peer is one connection. Its frames are read by a single goroutine, so that a computer that goes
// away is noticed while a command runs.
type peer struct {
	*link.Conn
	in  chan frame
	ctx context.Context // ends with the connection, the permission or the service
}

// may asks for the permission again, for the computer whose pairing the connection was made with.
// Another one may have been paired and allowed since: that permission is not this computer's.
func (d *Device) may(pair string) (ok bool, why string) {
	l, ok, why := Allowed(d.Home)
	if ok && pairOf(l.Key) != pair {
		return false, "this device is paired with another computer now"
	}
	return ok, why
}

func (d *Device) session(parent context.Context, c *link.Conn, pair string) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if c.SendJSON(link.TState, Hello{Name: d.Name, Version: d.Version, OS: runtime.GOOS + "/" + runtime.GOARCH, Home: userHome()}) != nil {
		return
	}
	p := &peer{c, make(chan frame, 4), ctx}
	go func() {
		defer cancel()
		for {
			kind, b, err := c.Recv()
			if err != nil {
				return
			}
			if kind == link.TNote {
				continue
			}
			select {
			case p.in <- frame{kind, b}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { // the permission can be taken back in the middle of a command
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ok, _ := d.may(pair); ok {
					continue
				}
				// Looked at twice: a file that is just being replaced can be unreadable for a moment.
				time.Sleep(100 * time.Millisecond)
				if ok, _ := d.may(pair); !ok {
					cancel()
					return
				}
			}
		}
	}()
	alive := c.Alive()
	defer alive()
	for {
		f, ok := p.next()
		if !ok || f.kind != link.TTask {
			return
		}
		var op Op
		if json.Unmarshal(f.b, &op) != nil {
			return
		}
		if ok, why := d.may(pair); !ok {
			c.Refuse(why)
			return
		}
		d.learn(op.Hosts)
		r, err := d.do(p, op)
		if err != nil {
			r.OK, r.Error = false, err.Error()
		} else {
			r.OK = true
		}
		if op.Do != DoPing && op.Do != DoLog && op.Do != DoStat {
			result := "ok"
			if err != nil {
				result = err.Error()
			} else if op.Do == DoRun {
				result = fmt.Sprintf("exit %d after %.1f s", r.Exit, r.Seconds)
			} else if r.ID != "" {
				result = "ok, change " + r.ID
			}
			what := op.Path + op.Addr
			if op.Do == DoRun {
				what = fmt.Sprintf("%q", op.Argv)
				if len(op.Script) > 0 {
					what += fmt.Sprintf(" with script %s, SHA-256 %s", filepath.Base(op.ScriptName), sum(op.Script))
				}
			} else if op.Do == DoUndo {
				what = strings.TrimSpace(op.ID + " " + r.Path)
			}
			record(d.Home, Event{Do: op.Do, What: what, Result: result})
		}
		if c.SendJSON(link.TResult, r) != nil {
			return
		}
	}
}

func (p *peer) next() (frame, bool) {
	select {
	case f := <-p.in:
		return f, true
	case <-p.ctx.Done():
		return frame{}, false
	}
}

func (d *Device) do(p *peer, op Op) (Reply, error) {
	switch op.Do {
	case DoPing:
		return Reply{}, nil
	case DoRun:
		return d.run(p, op)
	case DoGet:
		return d.get(p, op)
	case DoPut:
		return d.put(p, op)
	case DoStat:
		name, err := path(op.Path)
		if err != nil {
			return Reply{}, err
		}
		if name, err = store.Resolve(name); err != nil {
			return Reply{}, err
		}
		_, _, have, err := now(name)
		return Reply{Path: name, Sum: have}, err
	case DoList:
		return d.list(op)
	case DoUndo:
		return d.undo(op.ID)
	case DoLog:
		es := Log(d.Home, min(max(op.N, 1), 200))
		return Reply{Log: es[len(es)-fitting(len(es), func(i int) any { return es[len(es)-1-i] }):]}, nil
	case DoJoin:
		return d.join(op)
	}
	return Reply{}, fmt.Errorf("the device's JunkMaxxer %s does not know %q; update it with jm remote update", d.Version, op.Do)
}

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// path makes a path of the request absolute; a relative one starts in the user's folder.
func path(p string) (string, error) {
	if p == "" {
		return "", errors.New("no path given")
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p), nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		p = "." + p[1:]
	}
	if filepath.VolumeName(p) != "" || p[0] == '/' || p[0] == '\\' {
		return "", fmt.Errorf("%s is not a full path on this device", p)
	}
	h := userHome()
	if h == "" {
		return "", errors.New("the user's folder is unknown here; give a full path")
	}
	return filepath.Join(h, p), nil
}

// output turns what a command prints into frames.
type output struct {
	c    *link.Conn
	kind byte
}

func (o output) Write(b []byte) (int, error) {
	for off := 0; off < len(b); off += chunk {
		if err := o.c.Send(link.TOutput, []byte{o.kind}, b[off:min(off+chunk, len(b))]); err != nil {
			return off, err
		}
	}
	return len(b), nil
}

func (d *Device) run(p *peer, op Op) (Reply, error) {
	if len(op.Argv) == 0 || op.Argv[0] == "" {
		return Reply{}, errors.New("no command given")
	}
	wd, err := path(map[bool]string{true: "~", false: op.Dir}[op.Dir == ""])
	if err != nil {
		return Reply{}, err
	}
	argv := append([]string(nil), op.Argv...)
	if len(op.Script) > 0 {
		tmp, err := os.MkdirTemp("", "jm-remote-")
		if err != nil {
			return Reply{}, err
		}
		defer os.RemoveAll(tmp)
		// Only the ending of the name matters: PowerShell insists on .ps1.
		file := filepath.Join(tmp, "script"+cleanExt(op.ScriptName))
		if err := os.WriteFile(file, op.Script, 0o700); err != nil {
			return Reply{}, err
		}
		for i := range argv {
			argv[i] = strings.ReplaceAll(argv[i], "{}", file)
		}
	}
	var pol *policy.Policy
	loaded, perr := policy.Load(d.Home)
	if perr == nil {
		pol = &loaded
	}
	gov := govern.Options{PerJobMB: govern.DefaultPerJobMB}
	plan := govern.Build(pol, perr, gov, os.Environ())
	var lease *share.Lease
	if pol != nil {
		// This device's own work and the other computer's share one RAM budget.
		l, err := share.Acquire(p.ctx, d.Home, share.Ask{What: "remote " + share.Name(argv), Want: plan.Jobs, PerJobMB: plan.PerJobMB,
			BudgetMB: pol.JobRAMMB(), Wait: share.DefaultWait, Note: func(s string) { fmt.Fprintln(output{p.Conn, 2}, "jm:", s) }})
		switch {
		case p.ctx.Err() != nil:
			return Reply{}, errors.New("stopped: the connection ended or the permission was taken back")
		case err == nil:
			lease = l
			gov.ShareJobs = l.Jobs
			plan = govern.Build(pol, perr, gov, os.Environ())
		}
	}
	defer lease.Release()
	limit := time.Duration(min(max(op.TimeoutSec, 1), 24*3600)) * time.Second
	ctx, cancel := context.WithTimeout(p.ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = wd
	cmd.Env = append(append(os.Environ(), plan.Env()...), lease.Env()...)
	cmd.Stdout, cmd.Stderr = output{p.Conn, 1}, output{p.Conn, 2}
	cmd.WaitDelay = 5 * time.Second
	cmd.Cancel = func() error { return stopTree(cmd.Process) }
	d.logf("remote: run %q", op.Argv)
	start := time.Now()
	err = cmd.Run()
	r := Reply{Seconds: time.Since(start).Seconds(), Exit: -1}
	if cmd.ProcessState != nil {
		r.Exit = cmd.ProcessState.ExitCode()
	}
	var exit *exec.ExitError
	switch {
	case p.ctx.Err() != nil:
		return r, errors.New("stopped: the connection ended or the permission was taken back")
	case ctx.Err() != nil:
		return r, fmt.Errorf("stopped after its time limit of %s (-timeout sets another)", limit)
	case errors.As(err, &exit), errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil:
		return r, nil
	}
	return r, err
}

func cleanExt(name string) string {
	e := filepath.Ext(name)
	if len(e) > 1 && len(e) <= 10 && store.ValidName(e[1:]) {
		return e
	}
	return ""
}

// stopTree ends a command that this package started. Where the system has a tool that also ends
// what the command itself started, that is used; elsewhere such children may stay.
func stopTree(p *os.Process) error {
	if root := os.Getenv("SystemRoot"); root != "" { // the system's own, not what is first on PATH
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if exec.CommandContext(ctx, filepath.Join(root, "System32", "taskkill.exe"), "/PID", strconv.Itoa(p.Pid), "/T", "/F").Run() == nil {
			return nil
		}
	}
	return p.Kill()
}

// open opens a regular file and nothing else: reading a pipe or a device could wait for ever.
func open(name string) (*os.File, os.FileInfo, error) {
	st, err := os.Stat(name)
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a file", name)
	}
	f, err := os.Open(name)
	return f, st, err
}

func (d *Device) get(p *peer, op Op) (Reply, error) {
	name, err := path(op.Path)
	if err != nil {
		return Reply{}, err
	}
	f, st, err := open(name)
	if err != nil {
		return Reply{Path: name}, err
	}
	defer f.Close()
	if st.Size() > MaxFile {
		return Reply{Path: name}, fmt.Errorf("the file has %d MB; the limit is %d", st.Size()>>20, MaxFile>>20)
	}
	n, sum, err := sendBytes(p.Conn, io.LimitReader(f, MaxFile+1))
	if err == nil && n > MaxFile {
		err = errors.New("the file grew past the limit while it was read")
	}
	return Reply{Path: name, Size: n, Sum: sum}, err
}

func (d *Device) list(op Op) (Reply, error) {
	name, err := path(op.Path)
	if err != nil {
		return Reply{}, err
	}
	r := Reply{Path: name}
	es, err := os.ReadDir(name)
	if err != nil {
		return r, err
	}
	if r.More = len(es) > maxEntries; r.More {
		es = es[:maxEntries]
	}
	for _, e := range es {
		x := Entry{Name: e.Name(), Dir: e.IsDir()}
		if st, err := e.Info(); err == nil {
			x.Time = st.ModTime().UTC().Truncate(time.Second)
			if !x.Dir {
				x.Size = st.Size()
			}
		}
		r.Entries = append(r.Entries, x)
	}
	if n := fitting(len(r.Entries), func(i int) any { return r.Entries[i] }); n < len(r.Entries) {
		r.Entries, r.More = r.Entries[:n], true
	}
	return r, nil
}

// fitting is how many of n values fit into one reply, which is one frame.
func fitting(n int, at func(int) any) int {
	room := link.MaxFrame - 64<<10
	for i := range n {
		b, _ := json.Marshal(at(i))
		if room -= len(b) + 1; room < 0 {
			return i
		}
	}
	return n
}

// guarded refuses a file in a folder that the device's policy protects. Windows has more than one
// name for a folder. The folders above the file are compared by identity too, and names of shares
// and devices are refused: a share can begin inside a protected folder, which then is not above it.
// So can a drive letter that stands for a folder or a share.
func (d *Device) guarded(name string) error {
	pol, err := policy.Load(d.Home)
	if errors.Is(err, policy.ErrMissing) || err == nil && len(pol.Protect) == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("which folders are protected here is unknown, so nothing was written: %w", err)
	}
	if strings.HasPrefix(name, `\\`) {
		return errors.New("this device protects folders, and with the name of a share or a device it cannot be told whether the file is in one; give its ordinary path")
	}
	if name, err = store.Resolve(name); err != nil { // a link may lead to another drive
		return err
	}
	if strings.HasPrefix(name, `\\`) {
		return errors.New("this device protects folders, and this path leads to a share or a device, so it cannot be told whether the file is in one")
	}
	vol, asked := filepath.VolumeName(name), false
	for _, keep := range pol.Protect {
		if _, err := store.Resolve(keep); err != nil {
			return fmt.Errorf("which folders are protected here is unknown, so nothing was written: %w", err)
		}
		no := fmt.Errorf("%s is protected by this device's policy", keep)
		if store.Inside(keep, name) {
			return no
		}
		k, err := os.Stat(keep)
		if err != nil {
			continue // not there: nothing in it to protect
		}
		if !asked && !strings.EqualFold(vol, filepath.VolumeName(keep)) {
			if err := realDrive(vol); err != nil {
				return err
			}
			asked = true
		}
		for at := name; ; at = filepath.Dir(at) {
			if st, err := os.Stat(at); err == nil && os.SameFile(k, st) {
				return no
			}
			if filepath.Dir(at) == at {
				break
			}
		}
	}
	return nil
}

// systemTool runs one of Windows' own programs, not what is first on PATH. A variable for the tests.
var systemTool = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", name), args...).Output()
}

// realDrive returns an error for a drive letter that stands for a folder (subst) or a share (net
// use), and when that cannot be told. The system's own tools know; what they answer is read without
// its words, which are translated. It is a variable for the tests.
var realDrive = func(vol string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	unsure := func(err error) error {
		return fmt.Errorf("this device protects folders, and it cannot be told whether %s is a drive of its own, so nothing was written: %w", vol, err)
	}
	list, err := systemTool(ctx, "subst.exe")
	if err != nil {
		return unsure(err)
	}
	no := fmt.Errorf("this device protects folders, and %s stands for a folder or a share, so it cannot be told whether the file is in one; give its ordinary path", vol)
	if isSubst(string(list), vol) {
		return no
	}
	_, err = systemTool(ctx, "net.exe", "use", vol) // fails for a letter that is not a share
	var exit *exec.ExitError
	switch {
	case err == nil:
		return no
	case ctx.Err() != nil || !errors.As(err, &exit):
		return unsure(err)
	}
	return nil
}

// isSubst looks for a drive in the list that subst prints: `X:\: => C:\folder`.
func isSubst(list, vol string) bool {
	for _, l := range strings.Split(list, "\n") {
		if at, _, ok := strings.Cut(l, "=>"); ok && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(at)), strings.ToUpper(vol)) {
			return true
		}
	}
	return false
}

// now looks at the file that would be replaced.
func now(name string) (there bool, mode os.FileMode, sum string, err error) {
	st, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, 0o644, "", nil
	}
	if err != nil {
		return true, 0, "", err
	}
	if !st.Mode().IsRegular() {
		return true, 0, "", fmt.Errorf("%s is not a file", name)
	}
	if sum = deploy.FileSHA256(name); sum == "" {
		return true, 0, "", fmt.Errorf("%s cannot be read", name)
	}
	return true, st.Mode().Perm(), sum, nil
}

func mayWrite(there bool, seen, sum string) error {
	if rules.WriteOK(there, seen == "", seen == sum) {
		return nil
	}
	switch {
	case !there:
		return errors.New("the file is not there any more; nothing was written")
	case seen == "":
		return errors.New("there already is a file with this name; nothing was written (-over replaces it)")
	}
	return errors.New("the file has changed since it was read; nothing was written")
}

func (d *Device) put(p *peer, op Op) (Reply, error) {
	name, err := path(op.Path)
	if err != nil {
		return Reply{}, err
	}
	if name, err = store.Resolve(name); err != nil { // a link stays a link
		return Reply{}, err
	}
	r := Reply{Path: name}
	if op.Size < 0 || op.Size > MaxFile {
		return r, fmt.Errorf("the file has %d MB; the limit is %d", op.Size>>20, MaxFile>>20)
	}
	if err := d.guarded(name); err != nil {
		return r, err
	}
	there, _, have, err := now(name)
	if err == nil {
		err = mayWrite(there, op.Seen, have)
	}
	if err != nil {
		return r, err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return r, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), ".jm-remote-*")
	if err != nil {
		return r, err
	}
	defer os.Remove(tmp.Name()) // gone already when it went well
	defer tmp.Close()
	if err := p.SendJSON(link.THave, Reply{OK: true}); err != nil { // "send it"
		return r, err
	}
	h, got := sha256.New(), int64(0)
	for got < op.Size {
		f, ok := p.next()
		if !ok || f.kind != link.TChunk || len(f.b) == 0 || got+int64(len(f.b)) > op.Size {
			return r, errors.New("the file did not arrive completely; nothing was written")
		}
		h.Write(f.b)
		if _, err := tmp.Write(f.b); err != nil {
			p.cancelSend()
			return r, err
		}
		got += int64(len(f.b))
	}
	if hex.EncodeToString(h.Sum(nil)) != op.Sum {
		return r, errors.New("the file arrived damaged; nothing was written")
	}
	if err := tmp.Sync(); err != nil {
		return r, err
	}
	if err := tmp.Close(); err != nil {
		return r, err
	}
	r.Size, r.Sum = got, op.Sum
	r.ID, err = d.replace(name, tmp.Name(), op.Seen, op.Sum)
	return r, err
}

// cancelSend ends a conversation whose remaining chunks nobody will read.
func (p *peer) cancelSend() {
	_ = p.Send(link.TRefuse, []byte("the device could not write the file (is its disk full?)"))
	p.Close()
}

// change is the record of one replaced file.
type change struct {
	Path string    `json:"path"`
	Had  string    `json:"had"` // SHA-256 of the old content; "" if there was no file
	New  string    `json:"new"`
	Time time.Time `json:"time"`
}

func undoDir(home string) string { return filepath.Join(dir(home), "undo") }

// replace moves the finished file into place, after keeping what was there.
func (d *Device) replace(name, with, seen, sum string) (id string, err error) {
	d.files.Lock()
	defer d.files.Unlock()
	there, mode, have, err := now(name) // again: receiving took time
	if err == nil {
		err = mayWrite(there, seen, have)
	}
	if err != nil {
		return "", err
	}
	if have == sum {
		return "", nil // already so
	}
	r, err := store.RandHex(3)
	if err != nil {
		return "", err
	}
	id = time.Now().UTC().Format("20060102-150405.000000") + "-" + r
	id = strings.ReplaceAll(id, ".", "-")
	keep := filepath.Join(undoDir(d.Home), id)
	if err := os.MkdirAll(keep, 0o700); err != nil {
		return "", err
	}
	failed := func(err error) (string, error) { os.RemoveAll(keep); return "", err }
	if there {
		if err := copyFile(name, filepath.Join(keep, "old"), 0o600); err != nil {
			return failed(fmt.Errorf("the old file could not be kept, so nothing was written: %w", err))
		}
		if deploy.FileSHA256(filepath.Join(keep, "old")) != have {
			return failed(errors.New("the file changed while it was being kept; nothing was written"))
		}
	}
	b, err := json.Marshal(change{Path: name, Had: have, New: sum, Time: time.Now().UTC().Truncate(time.Second)})
	if err == nil {
		err = store.WriteFileAtomic(filepath.Join(keep, "change.json"), b, 0o600)
	}
	if err == nil {
		err = os.Chmod(with, mode)
	}
	if err == nil {
		err = os.Rename(with, name)
	}
	if err != nil {
		return failed(err)
	}
	d.prune()
	return id, nil
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func changes(home string) []string { // oldest first: the names start with the time
	es, _ := os.ReadDir(undoDir(home))
	var out []string
	for _, e := range es {
		if e.IsDir() && store.ValidName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// prune drops the oldest kept files, never the latest one.
func (d *Device) prune() {
	ids := changes(d.Home)
	var total int64
	for i := len(ids) - 1; i >= 0; i-- {
		at := filepath.Join(undoDir(d.Home), ids[i])
		if st, err := os.Stat(filepath.Join(at, "old")); err == nil {
			total += st.Size()
		}
		if n := len(ids) - i; n > 1 && (n > keepUndo || total > keepBytes) {
			_ = os.RemoveAll(at)
		}
	}
}

// undo puts back what a change replaced, if nobody has touched the file since. "" is the latest.
func (d *Device) undo(id string) (Reply, error) {
	d.files.Lock()
	defer d.files.Unlock()
	if id == "" {
		ids := changes(d.Home)
		if len(ids) == 0 {
			return Reply{}, errors.New("there is no change to undo")
		}
		id = ids[len(ids)-1]
	}
	r := Reply{ID: id}
	if !store.ValidName(id) {
		return r, fmt.Errorf("%q is not a change", id)
	}
	at := filepath.Join(undoDir(d.Home), id)
	b, err := os.ReadFile(filepath.Join(at, "change.json"))
	if err != nil {
		return r, fmt.Errorf("there is no change %s to undo", id)
	}
	var c change
	if err := json.Unmarshal(b, &c); err != nil {
		return r, err
	}
	r.Path = c.Path
	if err := d.guarded(c.Path); err != nil {
		return r, err
	}
	there, mode, have, err := now(c.Path)
	if err != nil {
		return r, err
	}
	if !rules.WriteOK(there, false, have == c.New) {
		return r, errors.New("the file has changed since then, so it was left alone")
	}
	if c.Had == "" {
		if err := os.Remove(c.Path); err != nil {
			return r, err
		}
	} else {
		if deploy.FileSHA256(filepath.Join(at, "old")) != c.Had {
			return r, errors.New("the kept copy is damaged, so the file was left alone")
		}
		r8, err := store.RandHex(4)
		if err != nil {
			return r, err
		}
		tmp := filepath.Join(filepath.Dir(c.Path), ".jm-remote-"+r8)
		if err = copyFile(filepath.Join(at, "old"), tmp, mode); err == nil {
			err = os.Rename(tmp, c.Path)
		}
		if err != nil {
			os.Remove(tmp)
			return r, err
		}
	}
	return r, os.RemoveAll(at)
}

// join starts the installed jm, which fetches the computer's version. It outlives this service,
// because the update replaces the service too; so it writes to a file and is not waited for.
func (d *Device) join(op Op) (Reply, error) {
	h, _, err := net.SplitHostPort(op.Addr)
	if ip := net.ParseIP(h); err != nil || ip == nil || !near(ip) {
		return Reply{}, fmt.Errorf("%q is not an address nearby", op.Addr)
	}
	if err := os.MkdirAll(dir(d.Home), 0o700); err != nil {
		return Reply{}, err
	}
	out, err := os.Create(filepath.Join(dir(d.Home), "join.log"))
	if err != nil {
		return Reply{}, err
	}
	defer out.Close()
	cmd := exec.Command(d.JM, "join", op.Addr)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return Reply{}, err
	}
	go func() { _ = cmd.Wait() }()
	return Reply{Path: out.Name()}, nil
}
