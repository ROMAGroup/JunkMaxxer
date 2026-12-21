// Package rules is JunkMaxxer's decision core: the small integer and boolean functions that decide
// how many jobs run, whether a claim fits a budget, whether the agent may act, and whether a change
// is kept. They are pure (no clock, no OS, no I/O) so that they can be stated twice: here, and in
// Lean under proofs/. The Lean side proves properties for every input (for example "the jobs
// chosen never need more RAM than the budget"); TestVectors checks that this Go code computes the
// same answers as the Lean definitions on vectors that Lean generated. A change to either side
// that breaks the agreement fails the check.
//
// All quantities are int64 and callers keep them inside policy bounds (at most 2^24 MB), so no
// product here can overflow.
package rules

// Jobs is how many parallel jobs fit: one CPU stays free, each job needs perJobMB of the RAM left
// for jobs, and there is always at least one. perJobMB <= 0 means "no RAM estimate": CPUs decide.
// Lean: JunkMaxxer.Budget.jobs.
func Jobs(cpus, jobRAMMB, perJobMB int64) int64 {
	n := max(cpus-1, 1)
	if perJobMB > 0 {
		n = min(n, jobRAMMB/perJobMB)
	}
	return max(n, 1)
}

// Admit reports whether a claim of need fits beside what is already held. budget <= 0 means the
// budget is not enforced. Lean: JunkMaxxer.Ledger.admit.
func Admit(held, need, budget int64) bool {
	return budget <= 0 || held+need <= budget
}

// AgentMayRun is the switch rule: the agent acts only when JunkMaxxer itself is enabled and the
// agent's own switch is on. Lean: JunkMaxxer.Switch.agentMayRun.
func AgentMayRun(master, agent bool) bool { return master && agent }

// Clamp bounds x to [lo, hi]. With lo > hi it returns lo. Lean: JunkMaxxer.Evolve.clamp.
func Clamp(x, lo, hi int64) int64 { return max(lo, min(x, hi)) }

// Keep decides whether a measured change is kept: the time after must be at least minGainPct
// percent lower than before. A change that did not measurably help is rolled back.
// Lean: JunkMaxxer.Evolve.keep.
func Keep(before, after, minGainPct int64) bool {
	return before > 0 && after > 0 && after*100 <= before*(100-minGainPct)
}

// Slow reports whether a measured rate has fallen below pct percent of its baseline.
// Lean: JunkMaxxer.Evolve.slow.
func Slow(rate, baseline, pct int64) bool {
	return baseline > 0 && rate*100 < baseline*pct
}

// LeaseLive reports whether a lease taken at heldAt with the given ttl is still live at now.
// Lean: JunkMaxxer.Lease.live.
func LeaseLive(heldAt, ttl, now int64) bool { return now < heldAt+ttl }

// Throttle scales a job count to pct percent, never below one job and never above the count it
// was given. Lean: JunkMaxxer.Evolve.throttle.
func Throttle(jobs, pct int64) int64 {
	return max(1, min(jobs, jobs*Clamp(pct, 1, 100)/100))
}
