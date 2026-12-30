package rules

// The decisions of running a check once for everybody who asks for it (internal/once).

// What a command that asks for a check does now.
const (
	OnceRun   int64 = 0 // run it
	OnceReuse int64 = 1 // take the pass that is on record
	OnceWait  int64 = 2 // somebody runs the same thing at this moment: wait for that result
)

// OnceNext decides that. pass says a pass with the same inputs is on record, age seconds old, and
// passes older than maxAge do not count. shaky says the same inputs have both passed and failed,
// fresh that the caller wants a run of its own, running that the same check runs right now.
// Lean: JunkMaxxer.Once.next.
func OnceNext(pass, shaky, fresh, running bool, age, maxAge int64) int64 {
	if fresh || shaky {
		return OnceRun
	}
	if pass && age < maxAge {
		return OnceReuse
	}
	if running {
		return OnceWait
	}
	return OnceRun
}

// OnceKeep decides whether a run goes on record: it passed, and its inputs were the same after it
// as before. Lean: JunkMaxxer.Once.keep.
func OnceKeep(passed, unchanged bool) bool { return passed && unchanged }
