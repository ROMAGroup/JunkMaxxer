// Package planner turns the operator's policy and a task manifest into a verdict, and runs the task
// only when the verdict is feasible. It probes nothing from the OS.
package planner

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"junkmaxxer/internal/chunk"
	"junkmaxxer/internal/policy"
	"junkmaxxer/internal/rules"
	"junkmaxxer/internal/share"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/task"
)

const gb = int64(1) << 30

// Jobs is how many parallel jobs the policy allows: one CPU stays free, and each job is assumed
// to need perJobMB, so the RAM left after kept resident caches (RAM budget - cache_reserve_mb)
// caps the count. It never returns less than 1.
func Jobs(p policy.Policy, perJobMB int64) int {
	return int(rules.Jobs(int64(runtime.NumCPU()), p.JobRAMMB(), perJobMB))
}

// Host builds the device's offer for a manifest from the policy.
func Host(m task.Manifest, p policy.Policy) task.Host {
	return task.Host{
		RAMBudgetMB:   p.JobRAMMB(), // resident caches the operator keeps are not available to jobs
		ScratchBudget: p.ScratchBudgetGB * gb,
		OutputBudget:  p.OutputBudgetGB * gb,
		Jobs:          Jobs(p, m.MemMB),
	}
}

type assessed struct {
	verdict task.Verdict
	chunks  []chunk.Chunk
	policy  policy.Policy
}

func assess(home string, m task.Manifest) (assessed, error) {
	p, err := policy.Load(home)
	if err != nil {
		return assessed{}, err
	}
	if store.Overlaps(home, m.Source) {
		return assessed{}, errors.New("source overlaps the grading home and cannot be used")
	}
	chunks, inv, err := chunk.Build(m)
	if err != nil {
		return assessed{}, err
	}
	v := task.Plan(m, inv, Host(m, p))
	if m.OutputDir != "" {
		if err := policy.CheckPlacement(home, p.Protect, m.OutputDir); err != nil {
			v.Blockers = append(v.Blockers, err.Error())
			v.Advice = append(v.Advice, "choose an output_dir outside the grading home and outside protected locations")
		}
		if store.Overlaps(m.Source, m.OutputDir) {
			v.Blockers = append(v.Blockers, "output_dir overlaps the source, so outputs would be read back as input")
		}
	}
	v.Feasible = len(v.Blockers) == 0
	return assessed{verdict: v, chunks: chunks, policy: p}, nil
}

// Assess measures the source and checks it against the policy. It runs nothing.
func Assess(home string, m task.Manifest) (task.Verdict, error) {
	a, err := assess(home, m)
	return a.verdict, err
}

// Run assesses the task and runs it only if it's feasible. The verdict is returned either way.
func Run(home string, m task.Manifest, opt chunk.Options) (task.Verdict, error) {
	a, err := assess(home, m)
	if err != nil {
		return a.verdict, err
	}
	opt.Protect = a.policy.Protect
	opt.ScratchBudget = a.policy.ScratchBudgetGB * gb
	opt.OutputBudget = a.policy.OutputBudgetGB * gb
	if m.OutputDir == "" {
		opt.OutputBudget = opt.ScratchBudget
	}
	v := a.verdict
	if v.Feasible && m.MemMB > 0 {
		ask := share.Ask{What: "task " + m.ID, Want: v.Concurrency, PerJobMB: m.MemMB, BudgetMB: a.policy.JobRAMMB(), Wait: share.DefaultWait}
		if opt.Log != nil {
			ask.Note = func(s string) { fmt.Fprintln(opt.Log, s) }
		}
		// Without the ledger the task runs as if nothing else did.
		if l, err := share.Acquire(context.Background(), home, ask); err == nil {
			defer l.Release()
			v.Concurrency = l.Jobs
			opt.Env = append(opt.Env, l.JobEnv()...)
		}
	}
	return a.verdict, chunk.Run(home, m, a.chunks, v, opt)
}
