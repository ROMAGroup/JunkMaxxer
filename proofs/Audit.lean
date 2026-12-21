/-
Prints the axioms each theorem rests on. `jm check` reads this output: every theorem listed in
internal/gate must appear, and none may rest on anything but Lean's three standard axioms. A proof
closed with `sorry` shows up here as `sorryAx` however it is hidden in the source.
Run: lake env lean Audit.lean
-/
import JunkMaxxer

#print axioms JunkMaxxer.Budget.cpuCap_pos
#print axioms JunkMaxxer.Budget.cpuCap_lt
#print axioms JunkMaxxer.Budget.jobs_pos
#print axioms JunkMaxxer.Budget.jobs_le_cpu
#print axioms JunkMaxxer.Budget.jobs_fit
#print axioms JunkMaxxer.Budget.jobs_mono_ram
#print axioms JunkMaxxer.Ledger.admit_sound
#print axioms JunkMaxxer.Ledger.sum_append
#print axioms JunkMaxxer.Ledger.step_inv
#print axioms JunkMaxxer.Ledger.reach_inv
#print axioms JunkMaxxer.Ledger.never_over
#print axioms JunkMaxxer.Ledger.total_is_recount
#print axioms JunkMaxxer.Ledger.admit_is_step
#print axioms JunkMaxxer.Switch.master_off
#print axioms JunkMaxxer.Switch.agent_off
#print axioms JunkMaxxer.Switch.needs_both
#print axioms JunkMaxxer.Evolve.clamp_ge
#print axioms JunkMaxxer.Evolve.clamp_le
#print axioms JunkMaxxer.Evolve.keep_faster
#print axioms JunkMaxxer.Evolve.settle_le
#print axioms JunkMaxxer.Evolve.run_le
#print axioms JunkMaxxer.Evolve.slow_below
#print axioms JunkMaxxer.Evolve.scaled_le
#print axioms JunkMaxxer.Evolve.throttle_pos
#print axioms JunkMaxxer.Evolve.throttle_le
#print axioms JunkMaxxer.Lease.live_holder_keeps
#print axioms JunkMaxxer.Lease.steal_only_after_expiry
#print axioms JunkMaxxer.Lease.fresh_is_live
