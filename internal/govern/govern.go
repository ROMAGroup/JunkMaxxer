// Package govern computes the environment that caps build/test parallelism and thread pools so a
// command fits the machine's declared budgets.
//
// Root cause it targets: oversubscription. Build tools and numeric libraries size themselves from
// the CPU count, not from free RAM. On a low-RAM machine N parallel compilers or test workers each
// assume they own the box, RAM overflows into swap/pagefile, and the disk becomes slow RAM (thrash).
// Separately, J processes that each start NumCPU threads contend for the same cores and caches. The
// fix is to set the job count from the RAM budget, and split the CPUs between jobs, before the
// command starts.
//
// It probes nothing from the OS beyond runtime.NumCPU. Budgets come from policy.json. Variables the
// user already set are never overridden; they are reported as kept.
package govern

import (
	"fmt"
	"runtime"
	"strings"

	"junkmaxxer/internal/planner"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/rules"
)

// DefaultPerJobMB is the RAM one build/test job is assumed to need when none is given.
const DefaultPerJobMB int64 = 1536

// Var is one environment setting with the reason for it.
type Var struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Why   string `json:"why"`
}

// Plan is the governed environment for one command.
type Plan struct {
	Jobs           int      `json:"jobs"`
	ThreadsPerJob  int      `json:"threads_per_job"`
	PerJobMB       int64    `json:"per_job_mb"`
	Source         string   `json:"source"` // where Jobs came from: flag, policy, or default
	Set            []Var    `json:"set"`
	Kept           []Var    `json:"kept,omitempty"` // already set by the user; left alone
	Notes          []string `json:"notes,omitempty"`
	CPUs           int      `json:"cpus"`
	PolicyRAMMB    int64    `json:"policy_ram_budget_mb,omitempty"`
	PolicyFoundErr string   `json:"policy_error,omitempty"`
	CacheReserveMB int64    `json:"cache_reserve_mb,omitempty"`
	Lean           bool     `json:"lean"`
}

// Options select the job count. Jobs > 0 overrides the policy-derived count.
type Options struct {
	Jobs     int
	PerJobMB int64
	// Lean stops build tools from leaving resident caches (daemons) behind after the run. It trades
	// warm reuse on the next run for RAM now; measure both with jm bench. See internal/cache.
	Lean bool
	// Measured says Jobs came from a jm tune sweep of this workload, so it is not second-guessed
	// against the RAM-budget estimate: the sweep already showed the machine carries it.
	Measured bool
	// CapPct, when between 1 and 99, scales the job count down to that percent (never below 1).
	// The background service sets it for a while when it measures the machine running slow. An
	// explicit -jobs is the operator's own choice and is not scaled.
	CapPct int
	CapWhy string
	// ShareJobs, when positive, is what the commands already running left of the RAM budget
	// (internal/share). It only lowers the count.
	ShareJobs int
}

// Build derives the plan. pol is nil when there is no usable policy; environ is the current
// environment (os.Environ()), used only to avoid overriding what the user set.
func Build(pol *policy.Policy, policyErr error, opt Options, environ []string) Plan {
	if opt.PerJobMB <= 0 {
		opt.PerJobMB = DefaultPerJobMB
	}
	cpus := runtime.NumCPU()
	p := Plan{PerJobMB: opt.PerJobMB, CPUs: cpus, Lean: opt.Lean}
	if policyErr != nil {
		p.PolicyFoundErr = policyErr.Error()
	}
	switch {
	case opt.Jobs > 0:
		p.Jobs, p.Source = opt.Jobs, "flag"
		if pol != nil && !opt.Measured && planner.Jobs(*pol, opt.PerJobMB) < opt.Jobs {
			p.Notes = append(p.Notes, fmt.Sprintf("-jobs %d exceeds the %d jobs the policy RAM budget allows at %d MB/job; expect swap/pagefile thrash", opt.Jobs, planner.Jobs(*pol, opt.PerJobMB), opt.PerJobMB))
		}
	case pol != nil:
		p.Jobs, p.Source = planner.Jobs(*pol, opt.PerJobMB), "policy"
		if p.Jobs < max(cpus-1, 1) {
			p.Notes = append(p.Notes, fmt.Sprintf("jobs=%d is capped by RAM (%d MB budget - %d MB kept caches, / %d MB per job), not by CPUs. If this workload's jobs are smaller, pass -per-job-mb: over-capping a workload that fits in RAM only costs throughput. Measured on go test (2026-12-20): 2 jobs at 1536 MB/job were 3.2x slower than 12 jobs at 256 MB/job, which matched ungoverned speed. Check with jm bench.", p.Jobs, pol.RAMBudgetMB, pol.CacheReserveMB, opt.PerJobMB))
		}
	default:
		p.Jobs, p.Source = 1, "default"
		p.Notes = append(p.Notes, "no usable policy.json, so jobs=1: JunkMaxxer does not guess hardware. Declare budgets (jm policy example) to allow more.")
	}
	if pol != nil {
		p.PolicyRAMMB = pol.RAMBudgetMB
		p.CacheReserveMB = pol.CacheReserveMB
	}
	if opt.CapPct > 0 && opt.CapPct < 100 && (opt.Jobs == 0 || opt.Measured) {
		if capped := int(rules.Throttle(int64(p.Jobs), int64(opt.CapPct))); capped < p.Jobs {
			p.Notes = append(p.Notes, fmt.Sprintf("jobs lowered from %d to %d by the JunkMaxxer service: %s (jm evolve shows it; jm off or -jobs N overrides)", p.Jobs, capped, opt.CapWhy))
			p.Jobs = capped
		}
	}
	if opt.ShareJobs > 0 && opt.ShareJobs < p.Jobs {
		p.Notes = append(p.Notes, fmt.Sprintf("jobs lowered from %d to %d: other governed commands hold the rest of the RAM budget (jm share lists them)", p.Jobs, opt.ShareJobs))
		p.Jobs = opt.ShareJobs
	}
	// Leave one CPU for the agent/editor/OS, then share the rest between jobs.
	p.ThreadsPerJob = max((cpus-1)/p.Jobs, 1)

	env, exact := envMap(environ)
	j := fmt.Sprint(p.Jobs)
	t := fmt.Sprint(p.ThreadsPerJob)
	add := func(name, value, why string) {
		if cur, ok := env[name]; ok && cur != "" {
			p.Kept = append(p.Kept, Var{Name: name, Value: cur, Why: "already set; not overridden"})
			return
		}
		p.Set = append(p.Set, Var{Name: name, Value: value, Why: why})
	}
	// appendFlag adds a flag to a space-separated flag variable unless the flag is already there.
	// A variable may receive several flags; they merge into one Set entry, because a second entry of
	// the same name would replace the first in the child environment.
	appendFlag := func(name, flagPrefix, flag, why string) {
		cur, isExact := exact[name]
		if other, ok := env[name]; ok && !isExact && other != "" {
			// Set under a differently-cased name. Where names are case-insensitive that is this
			// variable; where they aren't, it is a different one. Either way, leave it alone.
			p.Kept = append(p.Kept, Var{Name: name, Value: other, Why: "set under a differently-cased name; not touched"})
			return
		}
		if strings.Contains(cur, flagPrefix) {
			p.Kept = append(p.Kept, Var{Name: name, Value: cur, Why: "already sets " + strings.TrimSuffix(flagPrefix, "=") + "; not overridden"})
			return
		}
		for i := range p.Set {
			if p.Set[i].Name == name {
				p.Set[i].Value += " " + flag
				p.Set[i].Why += "; " + why
				return
			}
		}
		p.Set = append(p.Set, Var{Name: name, Value: strings.TrimSpace(cur + " " + flag), Why: why})
	}

	// Process-level parallelism: how many compilers/test workers run at once.
	appendFlag("GOFLAGS", "-p=", "-p="+j, "go build/test: at most "+j+" package build/test(s) at once")
	add("MAKEFLAGS", "-j"+j, "GNU make: at most "+j+" recipe(s) at once")
	add("CMAKE_BUILD_PARALLEL_LEVEL", j, "cmake --build (3.12+): at most "+j+" jobs; an explicit --parallel still wins")
	add("CARGO_BUILD_JOBS", j, "cargo: at most "+j+" rustc jobs")
	add("JOBS", j, "node-gyp native addon builds: at most "+j+" jobs")
	add("PYTEST_XDIST_AUTO_NUM_WORKERS", j, "pytest-xdist 3.1+: worker count used by -n auto / -n logical")
	appendFlag("GRADLE_OPTS", "org.gradle.workers.max", "-Dorg.gradle.workers.max="+j, "gradle: at most "+j+" workers")

	// Thread pools inside each job: stop J processes from each starting NumCPU threads.
	for _, name := range []string{"OMP_NUM_THREADS", "OPENBLAS_NUM_THREADS", "MKL_NUM_THREADS", "RAYON_NUM_THREADS"} {
		add(name, t, "thread pool per process: "+t+" thread(s) so "+j+" job(s) share "+fmt.Sprint(cpus)+" CPU(s) without oversubscription")
	}
	// Memory: an advisory heap target per Go process, so GC runs harder before the process grows into swap.
	add("GOMEMLIMIT", fmt.Sprintf("%dMiB", p.PerJobMB), "Go runtime soft memory limit (advisory): collect garbage before exceeding the per-job RAM share")

	// Resident caches: in lean mode, tools must not leave daemons holding RAM after the run.
	if opt.Lean {
		appendFlag("GRADLE_OPTS", "org.gradle.daemon=", "-Dorg.gradle.daemon=false", "lean: no resident Gradle daemon JVM after the build (its heap would hold RAM for up to 3h idle)")
		add("NX_DAEMON", "false", "lean: no resident Nx daemon/file watcher (overrides nx.json)")
		add("SCCACHE_IDLE_TIMEOUT", "60", "lean: an sccache server started by this run exits after 60s idle (read at server start)")
	}
	return p
}

// Env returns the variables to append to a child environment.
func (p Plan) Env() []string {
	out := make([]string, 0, len(p.Set))
	for _, v := range p.Set {
		out = append(out, v.Name+"="+v.Value)
	}
	return out
}

// Script renders the Set variables for a shell: sh (POSIX), ps (PowerShell) or cmd.
func (p Plan) Script(shell string) (string, error) {
	var b strings.Builder
	for _, v := range p.Set {
		switch shell {
		case "sh":
			fmt.Fprintf(&b, "export %s='%s'\n", v.Name, strings.ReplaceAll(v.Value, "'", `'\''`))
		case "ps":
			fmt.Fprintf(&b, "$env:%s = '%s'\n", v.Name, strings.ReplaceAll(v.Value, "'", "''"))
		case "cmd":
			// cmd has no reliable quoting for % and " inside a set value. Skip such a value and
			// say so, rather than emit a line that sets something else.
			if strings.ContainsAny(v.Value, "%\"") {
				fmt.Fprintf(&b, "rem skipped %s: its value contains %% or a quote; set it by hand\n", v.Name)
				continue
			}
			fmt.Fprintf(&b, "set \"%s=%s\"\n", v.Name, v.Value)
		default:
			return "", fmt.Errorf("unknown shell %q (want sh, ps or cmd)", shell)
		}
	}
	return b.String(), nil
}

// envMap indexes KEY=VALUE pairs twice: by upper-cased key and by exact key. Names are
// case-insensitive on some systems, so "is it already set?" is answered case-insensitively, which
// errs toward leaving a user's setting alone. Values are merged only from the exact name. Later
// entries win, as in exec.
func envMap(environ []string) (upper, exact map[string]string) {
	upper = make(map[string]string, len(environ))
	exact = make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			upper[strings.ToUpper(k)] = v
			exact[k] = v
		}
	}
	return upper, exact
}
