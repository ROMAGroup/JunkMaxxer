/-
Job counts from budgets. Go: internal/rules.Jobs (used by planner.Jobs, and so by jm env/exec).

Quantities are natural numbers: policy.json is validated to hold positive budgets, and the Go side
passes only non-negative values. Core Lean only: no Mathlib, so this builds in seconds.
-/
namespace JunkMaxxer.Budget

/-- CPUs available to jobs: one stays free for the agent/editor/OS, never fewer than one. -/
def cpuCap (cpus : Nat) : Nat := if cpus ≤ 2 then 1 else cpus - 1

/-- Parallel jobs. `perJob = 0` means "no RAM estimate": the CPUs decide. -/
def jobs (cpus jobRAM perJob : Nat) : Nat :=
  if perJob = 0 then cpuCap cpus
  else if jobRAM / perJob = 0 then 1
  else if jobRAM / perJob < cpuCap cpus then jobRAM / perJob
  else cpuCap cpus

theorem cpuCap_pos (cpus : Nat) : 1 ≤ cpuCap cpus := by
  unfold cpuCap
  split <;> omega

/-- One CPU is always left free on machines with more than one. -/
theorem cpuCap_lt (cpus : Nat) (h : 2 ≤ cpus) : cpuCap cpus < cpus := by
  unfold cpuCap
  split <;> omega

/-- There is always at least one job: governing never stops work outright. -/
theorem jobs_pos (cpus jobRAM perJob : Nat) : 1 ≤ jobs cpus jobRAM perJob := by
  have hc := cpuCap_pos cpus
  unfold jobs
  split
  · exact hc
  · split
    · omega
    · rename_i h1 h2
      split
      · exact Nat.pos_of_ne_zero h2
      · exact hc

/-- Jobs never exceed the CPU cap, whatever the RAM budget says. -/
theorem jobs_le_cpu (cpus jobRAM perJob : Nat) : jobs cpus jobRAM perJob ≤ cpuCap cpus := by
  have hc := cpuCap_pos cpus
  unfold jobs
  split
  · exact Nat.le_refl _
  · split
    · exact hc
    · split
      · omega
      · exact Nat.le_refl _

/-- The point of governing: when at least one job fits, the jobs chosen never need more RAM than
the budget. (When not even one fits, `jobs` is still 1; that case is `jobs_pos`, and the planner
reports it as a blocker rather than hiding it.) -/
theorem jobs_fit (cpus jobRAM perJob : Nat) (hp : 0 < perJob) (hfit : perJob ≤ jobRAM) :
    jobs cpus jobRAM perJob * perJob ≤ jobRAM := by
  unfold jobs
  split
  · omega
  · split
    · omega
    · split
      · exact Nat.div_mul_le_self jobRAM perJob
      · rename_i h1 h2 h3
        exact Nat.le_trans (Nat.mul_le_mul_right perJob (Nat.le_of_not_lt h3))
          (Nat.div_mul_le_self jobRAM perJob)

/-- More RAM never means fewer jobs. -/
theorem jobs_mono_ram (cpus r r' perJob : Nat) (h : r ≤ r') :
    jobs cpus r perJob ≤ jobs cpus r' perJob := by
  have hc := cpuCap_pos cpus
  have hd : r / perJob ≤ r' / perJob := Nat.div_le_div_right h
  unfold jobs
  split
  · exact Nat.le_refl _
  · generalize r / perJob = a at *
    generalize r' / perJob = b at *
    repeat' split
    all_goals omega

end JunkMaxxer.Budget
