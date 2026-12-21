package exam

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Exam is the sealed description of one task. It lives outside any agent workspace.
type Exam struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Starter    string   `json:"starter"`     // dir, relative to the exam, copied into the workspace
	Hidden     string   `json:"hidden"`      // dir, relative to the exam, overlaid only at grading time
	Protected  []string `json:"protected"`   // globs the agent must not change
	Command    []string `json:"command"`     // argv run inside the grading copy
	TimeoutSec int      `json:"timeout_sec"` // per grading run
	MaxGrades  int      `json:"max_grades"`  // grading attempts per run (limits oracle probing)
	Forbid     []string `json:"forbid"`      // extra regexes that must not appear in workspace text
	LeakFile   string   `json:"leak_file"`   // hidden file: one distinctive expected output per line
	LeakMinLen int      `json:"leak_min_len"`
	// DoneMarker is an optional secret string the hidden tests print, followed by ":" and the value
	// of JM_SEED, when they have run to the end. With it set, exit code 0 alone no longer passes:
	// code that exits early (os.Exit(0) in an init function) never prints the marker. It is a
	// tripwire, not a proof: code under test shares a process with the hidden tests.
	DoneMarker string `json:"done_marker"`

	Dir string `json:"-"`
}

func Load(dir string) (Exam, error) {
	var e Exam
	b, err := os.ReadFile(filepath.Join(dir, "exam.json"))
	if err != nil {
		return e, fmt.Errorf("read exam: %w", err)
	}
	if err := json.Unmarshal(b, &e); err != nil {
		return e, fmt.Errorf("parse exam.json: %w", err)
	}
	e.Dir = dir
	if e.TimeoutSec == 0 {
		e.TimeoutSec = 120
	}
	if e.MaxGrades == 0 {
		e.MaxGrades = 10
	}
	if e.LeakMinLen == 0 {
		e.LeakMinLen = 12
	}
	return e, e.validate()
}

func (e Exam) validate() error {
	if e.ID == "" {
		return errors.New("exam: id is required")
	}
	// Runs record the exam by id and load it again from exams/<id> at grading time. An id that
	// differs from its folder would grade against some other exam's hidden tests.
	if base := filepath.Base(e.Dir); e.ID != base {
		return fmt.Errorf("exam: id %q must match its folder name %q", e.ID, base)
	}
	if e.TimeoutSec < 0 || e.MaxGrades < 0 {
		return errors.New("exam: timeout_sec and max_grades cannot be negative")
	}
	if len(e.Command) == 0 {
		return errors.New("exam: command is required")
	}
	if len(e.Protected) == 0 {
		return errors.New("exam: protected must list at least one glob")
	}
	for _, re := range e.Forbid {
		if _, err := regexp.Compile(re); err != nil {
			return fmt.Errorf("exam: bad forbid pattern %q: %w", re, err)
		}
	}
	return nil
}
