package rules

// One RAM budget for every governed command on the machine (internal/share). Jobs keeps one command
// inside the budget; several agents that each run one need these.

// ShareJobs is how many jobs a command starts with now, beside commands that hold held MB of the
// budget; 0 means wait. It wants want jobs of perJob MB and accepts least. first says nobody was
// waiting before it, patient that it may still wait. Lean: JunkMaxxer.Share.jobs.
func ShareJobs(held, budget, perJob, want, least int64, first, patient bool) int64 {
	if first && held == 0 {
		return want
	}
	n := want
	if perJob > 0 {
		n = min(want, max(0, budget-held)/perJob)
	}
	switch {
	case first && n >= least:
		return n
	case patient:
		return 0
	}
	return least
}

// ShareMB is the RAM that n jobs of perJob MB are entered with: never more than the whole budget.
// Lean: JunkMaxxer.Share.claim.
func ShareMB(budget, perJob, n int64) int64 {
	if perJob > 0 && n > budget/perJob {
		return budget
	}
	return n * perJob
}
