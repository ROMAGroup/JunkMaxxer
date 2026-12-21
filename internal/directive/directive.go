// Package directive holds JunkMaxxer's directive: the one reason this project exists, and the
// rules every feature must follow to serve it.
//
// The directive is set in stone. Its exact bytes are pinned by a SHA-256 lock in
// directive_test.go, and the tests also require every entry document (README, AGENTS, DIRECTIVE)
// to quote Text verbatim, and CLAUDE and GEMINI to be nothing but an import of AGENTS. Changing
// the wording here, or dropping it from a doc, fails `go test ./...` and CI. A change is possible
// only as a deliberate, reviewed edit of the lock itself, never as a side effect.
package directive

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Text is the directive. Every JunkMaxxer feature must serve it, and none may work against it.
const Text = `JunkMaxxer exists to eke out maximum workstation performance for AI agents to run, build, and test on low-spec ("crappy") hardware.`

// Rules are the non-negotiable ways the directive is pursued. They come from AGENTS.md. A
// "speedup" that breaks a rule is not a speedup under this directive.
var Rules = []string{
	"Measure before and after. No performance claim without a recorded measurement of the same workload.",
	"Find the root-cause mechanism (compute, memory latency/cache misses, RAM pressure -> swap thrash, disk I/O wait, network latency/bandwidth, thermal throttling) and fix that, not the symptom.",
	"Minimize data movement: move less data, over a shorter distance, fewer times.",
	"Never trade the user's work or the machine's safety for speed: no silent deletion, no killing unknown processes, no disabling security features without warning and consent.",
	"Every change is reversible and documented with its rollback.",
	"JunkMaxxer itself must stay lightweight: one dependency-free binary. It is always on, as a background service that costs next to nothing while idle, acts only on what it has measured, and is switched off with one command.",
}

// Canonical is the exact byte string the lock covers: Text, then each rule, newline-separated.
func Canonical() string {
	return Text + "\n" + strings.Join(Rules, "\n")
}

// Hash is the SHA-256 of Canonical, hex-encoded. It identifies the directive version agents saw.
func Hash() string {
	sum := sha256.Sum256([]byte(Canonical()))
	return hex.EncodeToString(sum[:])
}

// Info is the directive in a form agents and tools can serialize.
type Info struct {
	Text  string   `json:"text"`
	Rules []string `json:"rules"`
	Hash  string   `json:"sha256"`
}

// Get returns the directive with its hash. Rules is a copy, so callers can't alter the original.
func Get() Info {
	return Info{Text: Text, Rules: append([]string(nil), Rules...), Hash: Hash()}
}
