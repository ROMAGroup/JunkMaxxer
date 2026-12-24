package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"junkmaxxer/internal/brief"
	"junkmaxxer/internal/cache"
	"junkmaxxer/internal/directive"
	"junkmaxxer/internal/exam"
	"junkmaxxer/internal/govern"
	"junkmaxxer/internal/grade"
	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/sizeguard"
	"junkmaxxer/internal/store"
)

type tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	run         func(args json.RawMessage) (any, error)
}

func toolsFor(role Role) []tool {
	all := []tool{
		{
			Name:        "jm_directive",
			Description: "JunkMaxxer's directive (set in stone) and its rules, with a sha256 that identifies the version. Every action taken through JunkMaxxer must serve it.",
			InputSchema: schema(map[string]any{}),
			run:         func(json.RawMessage) (any, error) { return directive.Get(), nil },
		},
		{
			Name:        "jm_env",
			Description: "Environment settings that cap build/test parallelism and thread pools to this machine's declared RAM budget (GOFLAGS -p, MAKEFLAGS, CMAKE_BUILD_PARALLEL_LEVEL, CARGO_BUILD_JOBS, JOBS, PYTEST_XDIST_AUTO_NUM_WORKERS, GRADLE_OPTS, OMP/OPENBLAS/MKL/RAYON threads, GOMEMLIMIT). Read-only: returns the settings, runs nothing. Apply them to the build/test commands you run, or run them through `jm exec`.",
			InputSchema: schema(map[string]any{
				"jobs":       prop("integer", "parallel jobs (default: derived from policy RAM budget; 1 without a policy)"),
				"per_job_mb": prop("integer", "RAM one build/test job needs, in MB (default 1536)"),
				"lean":       prop("boolean", "also stop build tools leaving resident daemons that hold RAM after the run (Gradle, Nx, sccache)"),
			}),
			run: runEnv,
		},
		{
			Name:        "jm_cache",
			Description: "Caches that take up RAM and how to maintain them: the OS file cache is reclaimable and must not be purged; resident caches (build daemons, language servers, WSL/Docker VMs) hold real RAM, so count kept ones in policy cache_reserve_mb and evict idle ones with the tool's own stop command. Read-only: lists entries (installed tools only unless all=true) with measure/maintain/evict/rollback guidance. Eviction is operator-run (jm cache stop).",
			InputSchema: schema(map[string]any{
				"all": prop("boolean", "include caches whose tool is not on PATH"),
			}),
			run: runCache,
		},
		{
			Name:        "jm_context",
			Description: "Full JunkMaxxer context for the agent: what JM is, the situation now (who holds the shared RAM, any job throttle, speed against this machine's usual, open findings, what was measured, what is not known), this machine's declared policy/device characteristics, root-cause optimization method, and how to optimize for this device and for crappy low-spec devices. Call this before planning work.",
			InputSchema: schema(map[string]any{
				"per_job_mb": prop("integer", "RAM each job needs, in MB (default 1536)"),
			}),
			run: runContext,
		},
		{
			Name:        "jm_status",
			Description: "Report the policy budgets for this machine and a safe parallel job count from CPU and policy.",
			InputSchema: schema(map[string]any{
				"per_job_mb": prop("integer", "RAM each job needs, in MB (default 1536)"),
			}),
			run: runStatus,
		},
		{
			Name:        "jm_size",
			Description: "Size of a directory tree against optional budgets, with its largest files. Refuses directories that overlap the grading home.",
			InputSchema: schema(map[string]any{
				"dir":         prop("string", "directory to scan (default: current directory)"),
				"max_mb":      prop("integer", "fail if the tree exceeds this many MB (0 = no limit)"),
				"max_file_mb": prop("integer", "fail if a file exceeds this many MB (0 = no limit)"),
			}),
			run: runSize,
		},
	}
	if role == RoleOperator {
		all = append(all,
			tool{
				Name:        "jm_prepare",
				Description: "Operator only. Start a graded run: copy the exam starter into an empty workspace and seal its protected files.",
				InputSchema: schema(map[string]any{
					"exam":      prop("string", "exam id"),
					"workspace": prop("string", "empty directory to create the workspace in"),
				}, "exam", "workspace"),
				run: runPrepare,
			},
			tool{
				Name:        "jm_grade",
				Description: "Operator only. Run every check for a run and return the pass/fail summary. Hidden test output is never returned.",
				InputSchema: schema(map[string]any{
					"run_id": prop("string", "run id from jm_prepare"),
				}, "run_id"),
				run: runGrade,
			},
			tool{
				Name:        "jm_verify",
				Description: "Operator only. Check a receipt's signature and that the workspace hasn't changed since grading.",
				InputSchema: schema(map[string]any{
					"run_id": prop("string", "run id"),
				}, "run_id"),
				run: runVerify,
			},
		)
	}
	all = append(all, agentTaskTools()...)
	all = append(all, reportTools()...)
	if role == RoleOperator {
		all = append(all, operatorTaskTools()...)
	}
	return all
}

func schema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": map[string]any{}}
	if props != nil {
		s["properties"] = props
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func prop(kind, desc string) map[string]any {
	return map[string]any{"type": kind, "description": desc}
}

func decode(args json.RawMessage, into any) error {
	if len(args) == 0 {
		return nil
	}
	return json.Unmarshal(args, into)
}

func runContext(args json.RawMessage) (any, error) {
	var p struct {
		PerJobMB int64 `json:"per_job_mb"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	if p.PerJobMB == 0 {
		p.PerJobMB = 1536
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	r := brief.Build(home, p.PerJobMB)
	// Over MCP the home's location is withheld: an agent has no use for it, and it is where the
	// hidden tests and the signing key live.
	r.Policy.Path = withheld
	r.Policy.Error = scrub(r.Policy.Error, home)
	return r, nil
}

const withheld = "<JM_HOME>/policy.json (location withheld over MCP)"

// scrub removes the home path from text returned to an MCP client.
func scrub(s, home string) string {
	if home == "" {
		return s
	}
	return strings.ReplaceAll(s, home, "<JM_HOME>")
}

// withoutHome is scrub for the text of an error, which often names the file it is about, under
// either spelling of the home: as configured, or with links resolved.
func withoutHome(s string) string {
	home, err := store.Home()
	if err != nil {
		return s
	}
	if r, err := store.Resolve(home); err == nil {
		s = scrub(s, r)
	}
	return scrub(s, home)
}

func runEnv(args json.RawMessage) (any, error) {
	var a struct {
		Jobs     int   `json:"jobs"`
		PerJobMB int64 `json:"per_job_mb"`
		Lean     bool  `json:"lean"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Jobs < 0 || a.PerJobMB < 0 {
		return nil, errors.New("jobs and per_job_mb cannot be negative")
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	var pol *policy.Policy
	p, perr := policy.Load(home)
	if perr == nil {
		pol = &p
	}
	plan := govern.Build(pol, perr, govern.Options{Jobs: a.Jobs, PerJobMB: a.PerJobMB, Lean: a.Lean}, os.Environ())
	plan.PolicyFoundErr = scrub(plan.PolicyFoundErr, home)
	return plan, nil
}

func runCache(args json.RawMessage) (any, error) {
	var a struct {
		All bool `json:"all"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	var out []cache.Entry
	for _, e := range cache.Installed() {
		if a.All || e.Installed {
			out = append(out, e)
		}
	}
	return out, nil
}

func runStatus(args json.RawMessage) (any, error) {
	var p struct {
		PerJobMB int64 `json:"per_job_mb"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	if p.PerJobMB == 0 {
		p.PerJobMB = 1536
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	pol, err := policy.Load(home)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"cpus":              runtime.NumCPU(),
		"go":                runtime.Version(),
		"ram_budget_mb":     pol.RAMBudgetMB,
		"scratch_budget_gb": pol.ScratchBudgetGB,
		"output_budget_gb":  pol.OutputBudgetGB,
		"parallel_jobs":     planner.Jobs(pol, p.PerJobMB),
	}, nil
}

func runSize(args json.RawMessage) (any, error) {
	var p struct {
		Dir       string `json:"dir"`
		MaxMB     int64  `json:"max_mb"`
		MaxFileMB int64  `json:"max_file_mb"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	if p.Dir == "" {
		p.Dir = "."
	}
	abs, err := filepath.Abs(p.Dir)
	if err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	if store.Overlaps(home, abs) {
		return nil, errors.New("directory overlaps the grading home and cannot be scanned")
	}
	rep, err := sizeguard.Scan(abs, sizeguard.DefaultIgnore, 5)
	if err != nil {
		return nil, err
	}
	viol := rep.Violations(sizeguard.Budget{MaxBytes: p.MaxMB << 20, MaxFileBytes: p.MaxFileMB << 20})
	if viol == nil {
		viol = []string{}
	}
	return map[string]any{
		"root":          rep.Root,
		"files":         rep.Files,
		"total_mb":      float64(rep.Bytes) / (1 << 20),
		"largest":       rep.Largest,
		"violations":    viol,
		"within_budget": len(viol) == 0,
	}, nil
}

func runPrepare(args json.RawMessage) (any, error) {
	var p struct {
		Exam      string `json:"exam"`
		Workspace string `json:"workspace"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	dir, err := store.ExamDir(home, p.Exam)
	if err != nil {
		return nil, err
	}
	ex, err := exam.Load(dir)
	if err != nil {
		return nil, err
	}
	runID, err := grade.Prepare(home, ex, p.Workspace)
	if err != nil {
		return nil, err
	}
	return map[string]any{"run_id": runID, "workspace": p.Workspace}, nil
}

func runGrade(args json.RawMessage) (any, error) {
	var p struct {
		RunID string `json:"run_id"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	rc, err := grade.Grade(home, p.RunID)
	if err != nil && !errors.Is(err, grade.ErrFailed) {
		return nil, err
	}
	return summarize(rc), nil
}

func runVerify(args json.RawMessage) (any, error) {
	var p struct {
		RunID string `json:"run_id"`
	}
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	rc, err := grade.Verify(home, p.RunID)
	if err != nil {
		return nil, fmt.Errorf("verification failed: %w", err)
	}
	return map[string]any{"valid": true, "run_id": rc.RunID, "passed": rc.Passed}, nil
}

// summarize carries the same evidence `jm grade` prints. It never includes hidden test output.
func summarize(rc grade.Receipt) map[string]any {
	codes := make([]int, 0, len(rc.Runs))
	hiddenOK := len(rc.Runs) > 0
	for _, r := range rc.Runs {
		codes = append(codes, r.ExitCode)
		hiddenOK = hiddenOK && r.ExitCode == 0 && !r.TimedOut
	}
	findings := make([]map[string]any, 0, len(rc.Findings))
	for _, f := range rc.Findings {
		findings = append(findings, map[string]any{"file": f.File, "line": f.Line, "rule": f.Rule})
	}
	return map[string]any{
		"run_id":       rc.RunID,
		"passed":       rc.Passed,
		"reproducible": rc.Reproducible,
		"protected": map[string]any{
			"ok":      rc.Tampered.Empty(),
			"changed": rc.Tampered.Changed,
			"added":   rc.Tampered.Added,
			"removed": rc.Tampered.Removed,
		},
		"static_scan":  map[string]any{"ok": len(findings) == 0, "findings": findings},
		"hidden_tests": map[string]any{"ok": hiddenOK, "exit_codes": codes},
	}
}
