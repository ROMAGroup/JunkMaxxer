package task

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"junkmaxxer/internal/store"
)

const (
	MB = int64(1) << 20
	GB = int64(1) << 30
)

const (
	maxChunkMB     = 1 << 20 // 1 TB
	maxOutputRatio = 1000
	maxTimeoutSec  = 30 * 24 * 3600
)

// Manifest describes one task: its source data, how to split it, and the command run per chunk.
type Manifest struct {
	ID            string   `json:"id"`
	Title         string   `json:"title,omitempty"`
	Source        string   `json:"source"`                    // directory (split files) or file (split bytes) or any path (split none)
	Split         string   `json:"split"`                     // files | bytes | none
	ChunkMB       int64    `json:"chunk_mb,omitempty"`        // target size of one chunk of input
	OutputRatio   float64  `json:"output_ratio,omitempty"`    // expected output bytes per input byte (default 1)
	OutputDir     string   `json:"output_dir,omitempty"`      // optional: put outputs on another volume
	MemMB         int64    `json:"mem_mb,omitempty"`          // RAM one job needs
	ThroughputMBs float64  `json:"throughput_mb_s,omitempty"` // measured or declared speed of one job
	DeadlineHours float64  `json:"deadline_hours,omitempty"`
	TimeoutSec    int      `json:"timeout_sec,omitempty"` // per chunk (default 3600)
	Command       []string `json:"command"`               // argv per chunk; {in} and {out} are substituted
	Reduce        []string `json:"reduce,omitempty"`      // optional argv run once after all chunks; {outdir} and {out}
}

// Load reads a manifest. Unknown fields are rejected, so a typo like "chunck_mb" can't pass silently.
func Load(path string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("parse %s: %w", path, err)
	}
	return m, m.Prepare()
}

// Prepare fills defaults, makes paths absolute and validates. It must run before Hash or Plan.
func (m *Manifest) Prepare() error {
	if !store.ValidName(m.ID) {
		return fmt.Errorf("task id %q must be letters, digits, '-' or '_'", m.ID)
	}
	if m.Source == "" {
		return errors.New("source is required")
	}
	abs, err := filepath.Abs(m.Source)
	if err != nil {
		return err
	}
	m.Source = abs
	if m.OutputDir != "" {
		abs, err := filepath.Abs(m.OutputDir)
		if err != nil {
			return err
		}
		m.OutputDir = abs
	}
	switch m.Split {
	case "files", "bytes", "none":
	default:
		return fmt.Errorf("split must be files, bytes or none, got %q", m.Split)
	}
	if m.Split != "none" && m.ChunkMB <= 0 {
		return fmt.Errorf("chunk_mb must be positive for split %q", m.Split)
	}
	// Upper bounds keep byte and duration arithmetic from overflowing into nonsense that would slip
	// past the budget checks.
	if m.ChunkMB > maxChunkMB {
		return fmt.Errorf("chunk_mb %d is too large (limit %d, which is 1 TB)", m.ChunkMB, maxChunkMB)
	}
	if m.OutputRatio == 0 {
		m.OutputRatio = 1
	}
	if m.OutputRatio < 0 || m.OutputRatio > maxOutputRatio {
		return fmt.Errorf("output_ratio must be between 0 and %d", maxOutputRatio)
	}
	if m.TimeoutSec == 0 {
		m.TimeoutSec = 3600
	}
	if m.TimeoutSec < 0 || m.TimeoutSec > maxTimeoutSec {
		return fmt.Errorf("timeout_sec must be between 1 and %d (30 days)", maxTimeoutSec)
	}
	if len(m.Command) == 0 {
		return errors.New("command is required")
	}
	if m.MemMB < 0 || m.ThroughputMBs < 0 || m.DeadlineHours < 0 {
		return errors.New("mem_mb, throughput_mb_s and deadline_hours cannot be negative")
	}
	return nil
}

// Hash identifies a prepared manifest. A run refuses to resume if its manifest has changed.
func (m Manifest) Hash() string {
	b, _ := json.Marshal(m)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Inventory is what the source looks like once the chunker has measured it.
type Inventory struct {
	Bytes        int64
	Files        int
	Chunks       int
	LargestChunk int64
}

// Host is what this device may offer a task. Every number comes from the operator's policy, not from
// a probe: the policy says how much may be used, and the runner stays within it.
type Host struct {
	RAMBudgetMB   int64 // RAM the policy lets task jobs plan to use
	ScratchBudget int64 // bytes of working space the policy allows at once
	OutputBudget  int64 // bytes of outputs allowed when output_dir is set
	Jobs          int   // parallel jobs allowed by CPUs and the RAM budget
}
