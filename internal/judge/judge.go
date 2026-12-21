// Package judge lets work be judged by a process the judged party cannot reach into.
//
// `jm check` and `jm lab try` sign their verdicts with the key in JM_HOME. Whoever asks for a
// verdict by running those commands therefore runs them with JM_HOME readable, and could sign a
// verdict of their own instead. This package separates asking from judging with a spool: a
// folder outside JM_HOME holding two sub-folders of small JSON files.
//
//	SPOOL/requests/<id>.json   written by a client: "check this repository", "try this variant"
//	SPOOL/results/<id>.json    written by the judge: the verdict, the request it answers, an HMAC
//
// The client side (Submit, Wait) needs the spool's path and nothing else. It never opens
// JM_HOME, so it works where JM_HOME cannot be read at all: inside a container that does not
// mount it (`jm box`), or under another OS account. The judge side (ProcessOne, Serve) runs
// where the key is, takes one request at a time, oldest first, and treats every request as
// hostile input: a size cap, no unknown fields, a strict id, two known kinds, absolute paths
// only, no path that overlaps JM_HOME or a protected location, and a cap on how many requests
// may wait. A request that fails any of that still gets an answer, a signed refusal, and is
// removed, so a bad file can neither stop the judge nor be retried for ever. A result is
// written once: a second request with a used id is dropped.
//
// What the spool does and does not do:
//
//   - It lets a party that cannot read JM_HOME get judged, and lets anyone holding the key
//     (Verify) tell a result the judge wrote from one somebody made up.
//   - By itself it stops nothing. An agent running as the judge's own user, outside a
//     container, can still read JM_HOME and the key directly; the spool only matters once
//     something else (a container, a second account) has put JM_HOME out of its reach.
//   - A client cannot verify a result: that takes the key, which is the point. Inside its box
//     an agent has to take the result file as it finds it.
//   - Clients write to the spool. A client can delete or overwrite requests, its own and other
//     clients', and can fill the disk. Whether it can also delete or replace results depends on
//     how it reaches the spool: `jm box` mounts results read-only, so a boxed client cannot;
//     a client with ordinary file access can do whatever the folder's permissions allow (keep
//     results writable by the judge only). In no case can a client produce a result that
//     verifies. Give clients that must not interfere with each other separate spools.
//   - A request may name any folder outside JM_HOME and the policy's protected paths. The judge
//     then runs that folder's own tests, or the lab target's commands in it. A client cannot
//     put code where it cannot write, but it can cause code that is already there to run.
//   - The verdict is only as good as what was judged. Judged code runs where internal/sandbox
//     says: in mode none that is the judge's own account, with the key in reach of the very
//     tests being run. See JUDGE.md for the three levels and their limits.
//   - A request names a folder. The judge resolves links in that path once and checks the
//     result against JM_HOME; a client that can swap the folder for a link afterwards can
//     still redirect the run. The gate and the lab refuse a home-overlapping folder again on
//     their own, which narrows that window without closing it.
package judge

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"junkmaxxer/internal/gate"
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/sandbox"
	"junkmaxxer/internal/store"
)

// The two things a client may ask for. There is no third.
const (
	KindCheck  = "check"   // run the gate on a repository
	KindLabTry = "lab-try" // judge a variant of a lab target against its baseline
)

// Limits on what the judge will read or queue.
const (
	MaxRequestBytes = 16 << 10 // a request is a few names and paths
	MaxPending      = 64       // requests allowed to wait; the newest beyond this are refused
	maxEnv          = 64       // settings in one lab-try request
	maxResultBytes  = 16 << 20 // a result holds a receipt with test output tails
	maxListed       = 4096     // directory entries looked at per pass
)

// Request is what a client writes. Every field is checked by the judge; see validate.
type Request struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Dir is an absolute host path: the repository (check), or the modified copy (lab-try,
	// where it may be empty for a variant that only changes settings).
	Dir    string   `json:"dir,omitempty"`
	Target string   `json:"target,omitempty"` // lab-try: the lab target's name
	Label  string   `json:"label,omitempty"`  // lab-try: a short name for the idea
	Env    []string `json:"env,omitempty"`    // lab-try: KEY=VALUE settings for the variant
}

// Result is what the judge writes.
type Result struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	// Request is the request file exactly as the judge read it, and RequestSHA the SHA-256 of
	// those bytes. A client can compare the digest with the file it wrote. Request is left out
	// when the file was not text, and both are empty when it was not read to its end (too
	// large, or not a regular file).
	Request    string `json:"request,omitempty"`
	RequestSHA string `json:"request_sha256"`
	// Error means no judgment was made: the request was refused, or could not be carried out.
	Error string `json:"error,omitempty"`
	// Verdict repeats the payload's verdict: PASS, FAIL or INCOMPLETE for a check; faster,
	// slower, no-difference, inconclusive or broken for a lab-try.
	Verdict string `json:"verdict,omitempty"`
	// Sandbox is the judge's setting for where judged commands run, as it was for this request.
	Sandbox string        `json:"sandbox,omitempty"`
	Check   *gate.Receipt `json:"check,omitempty"`
	LabTry  *lab.Result   `json:"lab_try,omitempty"`
	MAC     string        `json:"mac,omitempty"`
}

// DefaultSpool is where the spool lives unless the operator chose a place: beside the home,
// never inside it.
func DefaultSpool(home string) string { return filepath.Clean(home) + "-spool" }

// SpoolDir returns the spool of a home: the configured one, else the default.
func SpoolDir(home string) (string, error) {
	c, err := sandbox.Load(home)
	if err != nil {
		return "", err
	}
	if c.Spool != "" {
		return c.Spool, nil
	}
	return DefaultSpool(home), nil
}

func requestsDir(spool string) string { return filepath.Join(spool, "requests") }
func resultsDir(spool string) string  { return filepath.Join(spool, "results") }

// ResultPath is where the result of a request appears.
func ResultPath(spool, id string) string { return filepath.Join(resultsDir(spool), id+".json") }

// Ensure checks that the spool is a place the judge may write to, and creates it. The judge
// side calls it; a client never creates a spool.
func Ensure(home, spool string) error {
	if !filepath.IsAbs(spool) {
		return fmt.Errorf("the spool %q must be an absolute path", spool)
	}
	var protect []string
	p, err := policy.Load(home)
	switch {
	case err == nil:
		protect = p.Protect
	case !errors.Is(err, policy.ErrMissing):
		return err
	}
	if err := policy.CheckPlacement(home, protect, spool); err != nil {
		return fmt.Errorf("the spool cannot be there: %w", err)
	}
	for _, d := range []string{requestsDir(spool), resultsDir(spool)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Digest is the SHA-256 of a request file's bytes, as a result reports it.
func Digest(raw []byte) string {
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// --- client side: needs the spool path only ---

// NewID returns a fresh request id.
func NewID() (string, error) {
	r, err := store.RandHex(6)
	if err != nil {
		return "", err
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + r, nil
}

// Encode returns the bytes Submit writes for a request.
func Encode(req Request) ([]byte, error) { return json.Marshal(req) }

// Pending counts the requests waiting in a spool.
func Pending(spool string) (int, error) {
	names, err := listRequests(spool)
	return len(names), err
}

// Submit writes a request into the spool and returns its id (a new one if req.ID is empty).
// It opens nothing but the spool.
func Submit(spool string, req Request) (string, error) {
	if req.ID == "" {
		id, err := NewID()
		if err != nil {
			return "", err
		}
		req.ID = id
	}
	if !store.ValidName(req.ID) {
		return "", fmt.Errorf("invalid request id %q (letters, digits, _ and -)", req.ID)
	}
	if req.Kind != KindCheck && req.Kind != KindLabTry {
		return "", fmt.Errorf("unknown kind %q: a request is %s or %s", req.Kind, KindCheck, KindLabTry)
	}
	b, err := Encode(req)
	if err != nil {
		return "", err
	}
	if len(b) > MaxRequestBytes {
		return "", fmt.Errorf("the request is %d bytes; the judge reads at most %d", len(b), MaxRequestBytes)
	}
	if st, err := os.Stat(requestsDir(spool)); err != nil || !st.IsDir() {
		return "", fmt.Errorf("there is no judge spool at %s (the operator sets it up: jm judge status)", spool)
	}
	if n, err := Pending(spool); err == nil && n >= MaxPending {
		return "", fmt.Errorf("%d requests are already waiting for the judge; it takes no more until some are answered", n)
	}
	path := filepath.Join(requestsDir(spool), req.ID+".json")
	for _, p := range []string{path, ResultPath(spool, req.ID)} {
		if _, err := os.Lstat(p); err == nil {
			return "", fmt.Errorf("request id %s has been used already", req.ID)
		}
	}
	// World-readable on purpose: the judge may be another OS user, and a request is not secret.
	return req.ID, store.WriteFileAtomic(path, b, 0o644)
}

// Wait waits for the judge's answer to a request. The result it returns has NOT been verified:
// that needs the key, which a client does not have. Verify, on the judge's side, does it.
func Wait(spool, id string, timeout time.Duration) (Result, error) {
	if !store.ValidName(id) {
		return Result{}, fmt.Errorf("invalid request id %q", id)
	}
	path := ResultPath(spool, id)
	deadline := time.Now().Add(timeout)
	for pause := 100 * time.Millisecond; ; pause = min(2*pause, 2*time.Second) {
		// Results are renamed into place, so a file that exists is complete.
		if r, err := readResult(path); err == nil {
			if r.ID != id {
				return r, fmt.Errorf("%s holds the result of request %q, not of %s", path, r.ID, id)
			}
			return r, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		if !time.Now().Before(deadline) {
			return Result{}, fmt.Errorf("no result for %s after %s: is the judge running (jm judge serve)? The request stays queued", id, timeout)
		}
		time.Sleep(min(pause, time.Until(deadline)+time.Millisecond))
	}
}

func readResult(path string) (Result, error) {
	var r Result
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxResultBytes+1))
	if err != nil {
		return r, err
	}
	if len(b) > maxResultBytes {
		return r, fmt.Errorf("%s is too large to be a result", path)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("%s is not a result: %w", path, err)
	}
	return r, nil
}

// --- signing ---

// sign makes the HMAC of a result. The fixed first line keeps a result's signature from ever
// being valid for another kind of record signed with the same key (receipts, lab records).
func sign(key []byte, r Result) (string, error) {
	r.MAC = ""
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte("junkmaxxer judge result v1\n"))
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)), nil
}

// Verify checks that a result file was written by the judge of this home and has not been
// edited: the HMAC, that the request it carries is the one its digest names, and that the
// verdict it carries answers that request. It returns the result either way.
//
// It does not check that the judged folder is still as it was; for a check, `jm check verify`
// compares the receipt's tree hash with the disk.
func Verify(home, path string) (Result, error) {
	r, err := readResult(path)
	if err != nil {
		return r, err
	}
	key, err := store.Key(home)
	if err != nil {
		return r, err
	}
	want, err := sign(key, r)
	if err != nil || !hmac.Equal([]byte(want), []byte(r.MAC)) {
		return r, errors.New("the result's signature is wrong: it was edited, or was not written by the judge of this JM_HOME")
	}
	if r.Request != "" && Digest([]byte(r.Request)) != r.RequestSHA {
		return r, errors.New("the result is signed, but the request inside it is not the one its digest names")
	}
	if r.Check == nil && r.LabTry == nil {
		return r, nil // a signed refusal
	}
	req, why := parse([]byte(r.Request))
	switch {
	case r.Request == "" || why != "":
		return r, errors.New("the result carries a verdict but no readable request")
	case req.ID != r.ID:
		return r, fmt.Errorf("the result is for request %q but carries request %q", r.ID, req.ID)
	case req.Kind == KindCheck && r.Check != nil && r.LabTry == nil && r.Verdict == r.Check.Verdict:
	case req.Kind == KindLabTry && r.LabTry != nil && r.Check == nil && r.Verdict == r.LabTry.Decision.Verdict &&
		r.LabTry.Target == req.Target && r.LabTry.Variant.Label == req.Label:
	default:
		return r, errors.New("the result is signed, but its verdict does not answer the request inside it")
	}
	return r, nil
}

// --- reading requests: everything here is hostile input ---

// parse decodes a request strictly: one JSON object, known fields only, nothing after it.
func parse(raw []byte) (Request, string) {
	var req Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, "the request is not a JSON object with the known fields: " + err.Error()
	}
	if _, err := dec.Token(); err != io.EOF {
		return req, "the request has something after its JSON object"
	}
	return req, ""
}

// folder checks a path a client named, and returns it with links resolved.
func folder(home string, protect []string, p string) (string, string) {
	switch {
	case strings.ContainsRune(p, 0) || len(p) > 4096:
		return "", "the folder path is not a path"
	case !filepath.IsAbs(p):
		return "", "the folder must be an absolute path"
	}
	if err := policy.CheckPlacement(home, protect, p); err != nil {
		return "", err.Error()
	}
	r, err := store.Resolve(p)
	if err != nil {
		return "", "the folder path cannot be resolved"
	}
	if st, err := os.Stat(r); err != nil || !st.IsDir() {
		return "", "the folder does not exist"
	}
	return r, ""
}

// validate applies every rule a request must meet and returns the folder to judge, resolved.
// id is the name the request file was found under.
func validate(home string, protect []string, id string, req Request) (dir, why string) {
	if !store.ValidName(id) || req.ID != id {
		return "", "the request's id must be its file name (letters, digits, _ and -, at most 64)"
	}
	switch req.Kind {
	case KindCheck:
		if req.Target != "" || req.Label != "" || len(req.Env) > 0 {
			return "", "a check request has an id, a kind and a dir, and nothing else"
		}
		if req.Dir == "" {
			return "", "a check request needs dir: the repository to check"
		}
		return folder(home, protect, req.Dir)
	case KindLabTry:
		if !store.ValidName(req.Target) || !store.ValidName(req.Label) {
			return "", "a lab-try request needs a target and a label (letters, digits, _ and -)"
		}
		if len(req.Env) > maxEnv {
			return "", fmt.Sprintf("a lab-try request may carry at most %d settings", maxEnv)
		}
		for _, kv := range req.Env {
			k, _, ok := strings.Cut(kv, "=")
			up := strings.ToUpper(k)
			if !ok || k == "" || strings.ContainsAny(k, " \t\"\x00") || strings.ContainsRune(kv, 0) {
				return "", "a setting is not KEY=VALUE"
			}
			if strings.HasPrefix(up, "JM_") || up == "PATH" {
				return "", k + " cannot be set by a variant"
			}
		}
		if req.Dir == "" {
			return "", "" // settings only; the lab refuses a variant identical to the baseline
		}
		return folder(home, protect, req.Dir)
	}
	return "", fmt.Sprintf("unknown kind %q: a request is %s or %s", req.Kind, KindCheck, KindLabTry)
}

// listRequests returns the names (without .json) of waiting requests, oldest first. Files that
// are not *.json are someone's half-written temp files and are left alone.
func listRequests(spool string) ([]string, error) {
	d, err := os.Open(requestsDir(spool))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	// A bounded read: a client that creates a million files must not cost the judge its memory.
	ents, err := d.ReadDir(maxListed)
	if err != nil && err != io.EOF {
		return nil, err
	}
	type item struct {
		name string
		mod  time.Time
	}
	var items []item
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		it := item{name: name}
		if info, err := e.Info(); err == nil {
			it.mod = info.ModTime()
		}
		items = append(items, it)
	}
	slices.SortFunc(items, func(a, b item) int {
		if c := a.mod.Compare(b.mod); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.name
	}
	return names, nil
}

// readRequest reads a request file without following a link and without reading past the cap.
func readRequest(path string) (raw []byte, why string, err error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, "", err
	}
	if !before.Mode().IsRegular() {
		// A link here could point at the key. It is not opened.
		return nil, "the request is not a regular file", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "the judge cannot open the request file", nil
	}
	defer f.Close()
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		return nil, "the request file was replaced while it was being read", nil
	}
	raw, err = io.ReadAll(io.LimitReader(f, MaxRequestBytes+1))
	if err != nil {
		return nil, "the judge cannot read the request file", nil
	}
	if len(raw) > MaxRequestBytes {
		return nil, fmt.Sprintf("the request is larger than %d bytes", MaxRequestBytes), nil
	}
	return raw, "", nil
}
