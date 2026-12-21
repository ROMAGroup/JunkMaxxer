/-
Self-correction. Go: internal/rules.Clamp, Keep, Slow, Throttle, used by internal/evolve,
internal/watch and internal/govern.

The property that matters: whoever proposes a change (the built-in rules or a model), the measured
time of the canary never gets worse across any sequence of proposals, because a change is kept
only when `keep` holds and is undone otherwise (`run_le`).
-/
namespace JunkMaxxer.Evolve

/-- Go: max(lo, min(x, hi)). -/
def clamp (x lo hi : Nat) : Nat :=
  if x < lo then lo
  else if hi < x then (if hi < lo then lo else hi)
  else x

theorem clamp_ge (x lo hi : Nat) : lo ≤ clamp x lo hi := by
  unfold clamp
  split
  · exact Nat.le_refl lo
  · split
    · split <;> omega
    · omega

theorem clamp_le (x lo hi : Nat) (h : lo ≤ hi) : clamp x lo hi ≤ hi := by
  unfold clamp
  split
  · exact h
  · split
    · split <;> omega
    · omega

/-- A change is kept only if the time after is at least `gain` percent below the time before. -/
def keep (before after gain : Nat) : Bool :=
  decide (0 < before ∧ 0 < after ∧ after * 100 ≤ before * (100 - gain))

theorem keep_faster (before after gain : Nat) (hg : 0 < gain)
    (h : keep before after gain = true) : after < before := by
  unfold keep at h
  obtain ⟨hb, _, hle⟩ := of_decide_eq_true h
  have hm : before * (100 - gain) ≤ before * 99 := Nat.mul_le_mul_left before (by omega)
  omega

/-- The time in force after one proposal: the new one if kept, the old one if rolled back. -/
def settle (before after gain : Nat) : Nat :=
  if keep before after gain = true then after else before

theorem settle_le (before after gain : Nat) (hg : 0 < gain) :
    settle before after gain ≤ before := by
  unfold settle
  split
  · rename_i h
    have := keep_faster before after gain hg h
    omega
  · exact Nat.le_refl before

/-- The time in force after a whole sequence of proposals, each measured in turn. -/
def run (gain : Nat) : Nat → List Nat → Nat
  | before, [] => before
  | before, after :: rest => run gain (settle before after gain) rest

/-- No sequence of proposals, however chosen, leaves the canary slower than it started. -/
theorem run_le (gain : Nat) (hg : 0 < gain) (trials : List Nat) :
    ∀ before, run gain before trials ≤ before := by
  induction trials with
  | nil =>
    intro before
    show before ≤ before
    exact Nat.le_refl before
  | cons after rest ih =>
    intro before
    show run gain (settle before after gain) rest ≤ before
    exact Nat.le_trans (ih _) (settle_le before after gain hg)

/-- A rate counts as slow when it is below `pct` percent of the baseline. -/
def slow (rate baseline pct : Nat) : Bool :=
  decide (0 < baseline ∧ rate * 100 < baseline * pct)

/-- "Slow" is never reported for a rate at or above its baseline. -/
theorem slow_below (rate baseline pct : Nat) (hp : pct ≤ 100)
    (h : slow rate baseline pct = true) : rate < baseline := by
  unfold slow at h
  obtain ⟨_, hlt⟩ := of_decide_eq_true h
  have hm : baseline * pct ≤ baseline * 100 := Nat.mul_le_mul_left baseline hp
  omega

def scaled (jobs pct : Nat) : Nat := jobs * clamp pct 1 100 / 100

/-- Go: max(1, min(jobs, jobs * clamp(pct, 1, 100) / 100)). -/
def throttle (jobs pct : Nat) : Nat :=
  if scaled jobs pct = 0 then 1
  else if jobs < scaled jobs pct then jobs
  else scaled jobs pct

/-- Scaling by at most 100 percent never raises the count. -/
theorem scaled_le (jobs pct : Nat) : scaled jobs pct ≤ jobs := by
  unfold scaled
  have hc := clamp_le pct 1 100 (by omega)
  have h : jobs * clamp pct 1 100 ≤ 100 * jobs := by
    have := Nat.mul_le_mul_left jobs hc
    omega
  exact Nat.div_le_of_le_mul h

/-- A throttle never stops work: there is always at least one job. -/
theorem throttle_pos (jobs pct : Nat) : 1 ≤ throttle jobs pct := by
  have hs := scaled_le jobs pct
  unfold throttle
  split
  · omega
  · split <;> omega

/-- A throttle only ever lowers the job count. -/
theorem throttle_le (jobs pct : Nat) (h : 1 ≤ jobs) : throttle jobs pct ≤ jobs := by
  have hs := scaled_le jobs pct
  unfold throttle
  split
  · exact h
  · split <;> omega

end JunkMaxxer.Evolve
