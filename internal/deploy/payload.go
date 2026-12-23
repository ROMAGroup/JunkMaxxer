// Package deploy puts JunkMaxxer on another device. The fast computer does the work (compiling,
// hashing, planning); the slow one receives a finished binary, checks it and puts it in place.
//
// There are three ways in (a cable or network, a USB stick, SSH) and one installer behind all of
// them. What to do next is decided by the functions in internal/rules/deploy.go, which are proved
// in Lean; this package only carries the decisions out.
package deploy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/rules"
)

// ChunkSize is the unit of transfer, of checking and of resuming after a cable was pulled.
const ChunkSize = 64 << 10

// MaxPayload bounds what a device accepts, whatever the other end announces. A manifest for it
// fits in one frame.
const MaxPayload = 256 << 20

// Manifest describes one binary completely: a device that has it needs no trust in what follows.
type Manifest struct {
	Platform string `json:"platform"`
	Version  string `json:"version,omitempty"`
	Size     int64  `json:"size"`
	Chunk    int64  `json:"chunk"`
	SHA256   string `json:"sha256"`
	Chunks   []byte `json:"chunks,omitempty"` // the SHA-256 of every chunk, one after the other
}

// NewManifest reads and hashes a binary.
func NewManifest(platform, version string, r io.Reader) (Manifest, error) {
	m := Manifest{Platform: platform, Version: version, Chunk: ChunkSize}
	whole, buf := sha256.New(), make([]byte, ChunkSize)
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			h := sha256.Sum256(buf[:n])
			m.Chunks = append(m.Chunks, h[:]...)
			whole.Write(buf[:n])
			m.Size += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return m, err
		}
	}
	m.SHA256 = hex.EncodeToString(whole.Sum(nil))
	return m, m.Valid()
}

// Valid refuses a manifest that does not add up, before any of its numbers are used.
func (m Manifest) Valid() error {
	if m.Size <= 0 || m.Size > MaxPayload {
		return fmt.Errorf("a payload of %d bytes is not acceptable", m.Size)
	}
	if m.Chunk < 4<<10 || m.Chunk > 512<<10 {
		return fmt.Errorf("chunks of %d bytes are not acceptable", m.Chunk)
	}
	if int64(len(m.Chunks)) != rules.Chunks(m.Size, m.Chunk)*sha256.Size {
		return errors.New("the manifest has the wrong number of chunk hashes")
	}
	if b, err := hex.DecodeString(m.SHA256); err != nil || len(b) != sha256.Size {
		return errors.New("the manifest has no valid hash")
	}
	return nil
}

func (m Manifest) matches(i int64, data []byte) bool {
	if i < 0 || (i+1)*sha256.Size > int64(len(m.Chunks)) {
		return false
	}
	h := sha256.Sum256(data)
	return bytes.Equal(h[:], m.Chunks[i*sha256.Size:(i+1)*sha256.Size])
}

// FileSHA256 hashes a file; "" if it cannot be read.
func FileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Platforms are the devices worth preparing for, by name. The name is GOOS-GOARCH; two more cover
// processors that are too old for Go's defaults. Any other GOOS-GOARCH the toolchain knows works too.
var Platforms = []string{
	"windows-amd64", "windows-386", "windows-arm64",
	"linux-amd64", "linux-arm64", "linux-arm", "linux-386",
	"darwin-arm64", "darwin-amd64",
	"linux-386soft", // x86 without SSE2 (before about 2003)
	"linux-armv5",   // ARM without a floating-point unit
	"freebsd-amd64",
}

// Every choice Go leaves to the environment is pinned to the oldest processors it supports, so
// what this computer is set up for does not leak into a binary for another one.
var baseline = []string{"GOAMD64=v1", "GO386=sse2", "GOARM=6", "GOFLAGS=", "GOWORK=off"}

var variants = map[string][]string{
	"linux-386soft": {"GOOS=linux", "GOARCH=386", "GO386=softfloat"},
	"linux-armv5":   {"GOOS=linux", "GOARCH=arm", "GOARM=5"},
}

func platformEnv(name string) ([]string, error) {
	if v, ok := variants[name]; ok {
		return v, nil
	}
	goos, arch, ok := strings.Cut(name, "-")
	word := func(s string) bool {
		return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789") == ""
	}
	if !ok || !word(goos) || !word(arch) {
		return nil, fmt.Errorf("%q is not a platform; it looks like linux-arm64", name)
	}
	return []string{"GOOS=" + goos, "GOARCH=" + arch}, nil
}

// BinaryName is what the binary for a platform is called on disk.
func BinaryName(platform string) string {
	if strings.HasPrefix(platform, "windows-") {
		return "jm-" + platform + ".exe"
	}
	return "jm-" + platform
}

// Payloads finds or builds the binary for a platform. Building is this computer's job, whatever
// the other device is.
type Payloads struct {
	Dir     string // where binaries are kept
	Source  string // JunkMaxxer's source folder; "" if it is not on this computer
	Self    string // the running binary
	Host    string // its platform
	Version string
	Log     io.Writer
	// Go runs the go command in Source; replaced in tests.
	Go func(dir string, env []string, args ...string) error

	building sync.Mutex // one build at a time: this computer is in use
	mu       sync.Mutex // done; a finished binary is served while another one is being built
	done     map[string]Payload
	failed   map[string]failure
}

// failure is remembered for a while, so that asking again and again does not keep this computer
// compiling.
type failure struct {
	err error
	at  time.Time
}

const failureKept = 30 * time.Second

// Payload is a binary with its manifest.
type Payload struct {
	Path     string
	Manifest Manifest
}

// RunGo is the real Payloads.Go.
func RunGo(dir string, env []string, args ...string) error {
	c := exec.Command("go", args...)
	c.Dir, c.Env = dir, append(os.Environ(), env...)
	out, err := c.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FindSource looks for JunkMaxxer's source in the given folders and the folders above them.
func FindSource(from ...string) string {
	for _, d := range from {
		if d == "" {
			continue
		}
		d, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		for {
			if b, err := os.ReadFile(filepath.Join(d, "go.mod")); err == nil && slices.Contains(strings.Fields(string(b)), "junkmaxxer") {
				return d
			}
			up := filepath.Dir(d)
			if up == d {
				break
			}
			d = up
		}
	}
	return ""
}

func (p *Payloads) ready(platform string) (Payload, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pl, ok := p.done[platform]
	return pl, ok
}

// Get returns the binary for a platform: built from source when the source is here (Go's own
// build cache makes a repeat take about a second), else one that was built earlier, else this
// very binary when the platform is the same.
func (p *Payloads) Get(platform string) (Payload, error) {
	env, err := platformEnv(platform)
	if err != nil {
		return Payload{}, err
	}
	if pl, ok := p.ready(platform); ok {
		return pl, nil
	}
	p.building.Lock()
	defer p.building.Unlock()
	if pl, ok := p.ready(platform); ok { // built while waiting
		return pl, nil
	}
	if f := p.failed[platform]; f.err != nil && time.Since(f.at) < failureKept {
		return Payload{}, f.err
	}
	pl, err := p.make(platform, env)
	if p.failed == nil {
		p.failed = map[string]failure{}
	}
	p.failed[platform] = failure{err, time.Now()}
	return pl, err
}

// make is the work of Get; one at a time.
func (p *Payloads) make(platform string, env []string) (Payload, error) {
	path := filepath.Join(p.Dir, BinaryName(platform))
	var buildErr error
	if p.Source != "" {
		if p.Log != nil {
			fmt.Fprintf(p.Log, "building JunkMaxxer for %s ...\n", platform)
		}
		if err := os.MkdirAll(p.Dir, 0o700); err != nil {
			return Payload{}, err
		}
		tmp := path + ".new"
		buildErr = p.Go(p.Source, slices.Concat(baseline, env, []string{"CGO_ENABLED=0"}), "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", tmp, "./cmd/jm")
		if buildErr == nil {
			buildErr = os.Rename(tmp, path)
		}
		if buildErr != nil {
			os.Remove(tmp)
		}
	}
	if _, err := os.Stat(path); err != nil || p.Source != "" && buildErr != nil {
		// An older binary is not passed off as the current source.
		if platform != p.Host || p.Self == "" {
			if buildErr != nil {
				return Payload{}, buildErr
			}
			return Payload{}, fmt.Errorf("no JunkMaxxer binary for %s here: run this from JunkMaxxer's source folder with Go installed (or give -src), or put %s in %s", platform, BinaryName(platform), p.Dir)
		}
		path = p.Self
	}
	f, err := os.Open(path)
	if err != nil {
		return Payload{}, err
	}
	defer f.Close()
	m, err := NewManifest(platform, p.Version, f)
	if err != nil {
		return Payload{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done == nil {
		p.done = map[string]Payload{}
	}
	p.done[platform] = Payload{path, m}
	return p.done[platform], nil
}
