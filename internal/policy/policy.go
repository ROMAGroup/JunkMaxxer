// Package policy holds the operator's statement of what this machine may use and what must never be
// touched. Nothing is probed from the OS. The operator states the budgets, and the runner enforces
// them by counting what it writes. Protected paths are checked by every code path that writes or
// deletes, so no command can remove them.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"junkmaxxer/internal/store"
)

const File = "policy.json"

const maxBudget = 1 << 24 // 16 TB of RAM in MB, 16 PB of disk in GB

// ErrMissing means no policy file exists yet. Commands that need budgets refuse to run without one.
var ErrMissing = errors.New("no policy file")

// Device is operator-declared hardware/software context. JunkMaxxer does not probe the OS;
// these fields let the operator tell agents what this machine is.
type Device struct {
	Name        string `json:"name,omitempty"`
	OS          string `json:"os,omitempty"`
	Arch        string `json:"arch,omitempty"`
	CPUCores    int    `json:"cpu_cores,omitempty"`
	RAMTotalMB  int64  `json:"ram_total_mb,omitempty"`
	StorageKind string `json:"storage_kind,omitempty"` // e.g. hdd, ssd, nvme, mixed, unknown
	StorageGB   int64  `json:"storage_gb,omitempty"`
	Network     string `json:"network,omitempty"` // e.g. slow wifi, 100mbps ethernet
	Notes       string `json:"notes,omitempty"`
}

type Policy struct {
	Purpose     string `json:"purpose,omitempty"`
	RAMBudgetMB int64  `json:"ram_budget_mb"`
	// CacheReserveMB is RAM inside the budget held by resident caches the operator chooses to keep
	// (build daemons, language servers, a WSL/Docker VM). They are not reclaimable, so jobs are
	// planned from RAMBudgetMB - CacheReserveMB. See jm cache.
	CacheReserveMB  int64    `json:"cache_reserve_mb,omitempty"`
	ScratchBudgetGB int64    `json:"scratch_budget_gb"`
	OutputBudgetGB  int64    `json:"output_budget_gb,omitempty"`
	Protect         []string `json:"protect,omitempty"`
	Device          Device   `json:"device,omitempty"`
}

const example = `{
  "purpose": "runs agent experiments; the protected folder holds results that must survive",
  "ram_budget_mb": 6144,
  "cache_reserve_mb": 1024,
  "scratch_budget_gb": 150,
  "output_budget_gb": 40,
  "protect": ["C:/Users/you/keep-these-results"],
  "device": {
    "name": "old laptop",
    "os": "linux/windows/mac (operator-declared)",
    "arch": "amd64/arm64/...",
    "cpu_cores": 4,
    "ram_total_mb": 8192,
    "storage_kind": "hdd|ssd|nvme|mixed|unknown",
    "storage_gb": 256,
    "network": "slow wifi",
    "notes": "what this machine is bad/good at"
  }
}
`

// Example returns a template to copy into the grading home as policy.json. Every value must be
// set for this machine. The template is not a recommendation for any particular device.
func Example() string { return example }

// Path is where the policy lives: in the grading home, outside any agent workspace.
func Path(home string) string { return filepath.Join(home, File) }

// Load reads and validates the policy. It rejects unknown fields, so a typo can't silently drop a budget.
func Load(home string) (Policy, error) {
	b, err := os.ReadFile(Path(home))
	if errors.Is(err, fs.ErrNotExist) {
		if _, lerr := os.Lstat(Path(home)); !errors.Is(lerr, fs.ErrNotExist) {
			// A link whose target is gone: a policy was set up, and can't be read now.
			return Policy{}, err
		}
		return Policy{}, fmt.Errorf("%w at %s; create it with this machine's budgets (jm policy example shows the format)", ErrMissing, Path(home))
	}
	if err != nil {
		return Policy{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return Policy{}, fmt.Errorf("parse %s: %w", Path(home), err)
	}
	return p.validate()
}

// JobRAMMB is the RAM left for jobs after resident caches the operator keeps.
func (p Policy) JobRAMMB() int64 { return p.RAMBudgetMB - p.CacheReserveMB }

func (p Policy) validate() (Policy, error) {
	if p.RAMBudgetMB <= 0 {
		return p, errors.New("ram_budget_mb must be positive: the most RAM task jobs may plan to use")
	}
	if p.ScratchBudgetGB <= 0 {
		return p, errors.New("scratch_budget_gb must be positive: the most working space a task may hold at once")
	}
	// Bounds keep MB/GB-to-byte arithmetic far from int64 overflow.
	if p.RAMBudgetMB > maxBudget || p.ScratchBudgetGB > maxBudget || p.OutputBudgetGB > maxBudget {
		return p, fmt.Errorf("budgets above %d are not accepted: check the units (ram in MB, scratch and output in GB)", maxBudget)
	}
	if p.CacheReserveMB < 0 || p.CacheReserveMB >= p.RAMBudgetMB {
		return p, errors.New("cache_reserve_mb must be at least 0 and less than ram_budget_mb: it is the part of the RAM budget held by resident caches you keep (jm cache)")
	}
	if p.OutputBudgetGB < 0 {
		return p, errors.New("output_budget_gb cannot be negative")
	}
	for i, s := range p.Protect {
		if s == "" || !filepath.IsAbs(s) {
			return p, fmt.Errorf("protect entry %q must be an absolute path", s)
		}
		p.Protect[i] = filepath.Clean(s)
	}
	return p, nil
}

// Save validates p and writes it as the policy. The previous file, if any, is kept beside it as
// policy.json.bak, so a change can be rolled back by copying that file back.
func Save(home string, p Policy) (backup string, err error) {
	p, err = p.validate()
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	if old, rerr := os.ReadFile(Path(home)); rerr == nil {
		backup = Path(home) + ".bak"
		if err := store.WriteFileAtomic(backup, old, 0o600); err != nil {
			return "", err
		}
	}
	return backup, store.WriteFileAtomic(Path(home), append(b, '\n'), 0o600)
}

// Protected reports whether path is, is inside, or contains a protected entry.
func (p Policy) Protected(path string) bool { return Overlapping(p.Protect, path) }

// ProtectedPaths returns the protected locations of a home. No policy means none are declared. A
// policy that exists but cannot be read is an error: it may list folders that must not be touched,
// so the caller must refuse instead of going on without them.
func ProtectedPaths(home string) ([]string, error) {
	p, err := Load(home)
	if errors.Is(err, ErrMissing) {
		return nil, nil
	}
	return p.Protect, err
}

// Overlapping reports whether path touches any protected entry. Containment is checked both ways:
// deleting a parent would also delete a protected child.
func Overlapping(protect []string, path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return true
	}
	for _, s := range protect {
		if store.Overlaps(s, abs) {
			return true
		}
	}
	return false
}

// CheckPlacement refuses paths where JunkMaxxer must not write: the grading home, or a protected location.
func CheckPlacement(home string, protect []string, paths ...string) error {
	for _, p := range paths {
		if store.Overlaps(home, p) {
			return fmt.Errorf("%s overlaps the grading home and cannot be used", p)
		}
		if Overlapping(protect, p) {
			return fmt.Errorf("%s overlaps a protected location in policy.json", p)
		}
	}
	return nil
}
