import JunkMaxxer.Budget

/-
One RAM budget shared by every governed command on the machine. Go: internal/rules.ShareJobs and
ShareMB, used by internal/share (jm exec, jm bench, jm run, jm remote run, the service's canary).

`Budget.jobs_fit` is about one command. Two agents that each run one are both inside the budget and
together over it (`separate_budgets_overshoot`), which on a machine short of RAM is the swap thrash
that governing exists to prevent. Here the budget belongs to the machine: a command starts with
the jobs that still fit beside what is running, waits when not even its smallest count fits, and
after its patience runs out starts with that smallest count anyway, so nothing waits forever.

The ledger is one file changed under a lock, so each start and each end is one atomic step, and a
property that every step keeps holds under every interleaving of any number of agents.
-/
namespace JunkMaxxer.Share

/-- The gap: two commands, each of which fits the budget, need twice the budget together. -/
theorem separate_budgets_overshoot :
    Budget.jobs 8 4096 512 * 512 ≤ 4096 ∧
    4096 < Budget.jobs 8 4096 512 * 512 + Budget.jobs 8 4096 512 * 512 := by decide

/-- How many of the `want` jobs fit in what is left of the budget. -/
def room (held budget perJob want : Nat) : Nat :=
  if perJob = 0 then want else min want ((budget - held) / perJob)

/-- The jobs a command starts with now; 0 means wait. `least` is the smallest count it accepts,
`first` says nobody was waiting before it, `patient` that its waiting time is not over. -/
def jobs (held budget perJob want least : Nat) (first patient : Bool) : Nat :=
  if first = true ∧ held = 0 then want
  else if first = true ∧ 0 < room held budget perJob want ∧ least ≤ room held budget perJob want then
    room held budget perJob want
  else if patient = true then 0
  else least

/-- The RAM written into the ledger for it. A command that alone wants more than the budget takes
all of it. -/
def claim (budget perJob n : Nat) : Nat := min (n * perJob) budget

theorem room_fits (held budget perJob want : Nat) (hh : held ≤ budget) :
    held + room held budget perJob want * perJob ≤ budget := by
  unfold room
  split
  · rename_i h
    rw [h, Nat.mul_zero]
    omega
  · have h1 : min want ((budget - held) / perJob) * perJob ≤ (budget - held) / perJob * perJob :=
      Nat.mul_le_mul_right perJob (Nat.min_le_right _ _)
    have h2 := Nat.div_mul_le_self (budget - held) perJob
    omega

theorem room_le_want (held budget perJob want : Nat) : room held budget perJob want ≤ want := by
  unfold room
  split
  · exact Nat.le_refl _
  · exact Nat.min_le_left _ _

/-- Beside a ledger already over the budget there is no room for a job that needs any RAM. -/
theorem room_over (held budget perJob want : Nat) (hp : 0 < perJob) (h : budget ≤ held) :
    room held budget perJob want = 0 := by
  have e : budget - held = 0 := by omega
  unfold room
  rw [e, Nat.zero_div]
  split
  · omega
  · exact Nat.min_zero _

/-- The point: whatever starts without having waited too long fits beside everything running. -/
theorem patient_fits (held budget perJob want least : Nat) (first : Bool) (hp : 0 < perJob)
    (h : 0 < jobs held budget perJob want least first true) :
    held + claim budget perJob (jobs held budget perJob want least first true) ≤ budget := by
  unfold jobs at h ⊢
  unfold claim
  split
  · rename_i c
    have := Nat.min_le_right (want * perJob) budget
    omega
  · split
    · rename_i c
      by_cases ho : budget ≤ held
      · have := room_over held budget perJob want hp ho
        omega
      · have h1 := room_fits held budget perJob want (by omega)
        have h2 := Nat.min_le_left (room held budget perJob want * perJob) budget
        omega
    · rename_i c1 c2
      simp [c1, c2] at h

/-- Nothing running and nobody before it: it starts now, with all it wanted. So the machine never
sits idle while commands wait for each other. -/
theorem alone_starts (budget perJob want least : Nat) (patient : Bool) :
    jobs 0 budget perJob want least true patient = want := by
  unfold jobs
  simp

/-- The first in line waits only if its smallest count really does not fit. -/
theorem waits_only_when_full (held budget perJob want least : Nat) (hp : 0 < perJob)
    (hl : 0 < least) (hw : least ≤ want)
    (h : jobs held budget perJob want least true true = 0) :
    budget < held + least * perJob := by
  have hr : room held budget perJob want < least := by
    unfold jobs at h
    split at h
    · omega
    · split at h
      · omega
      · rename_i c1 c2
        apply Nat.lt_of_not_le
        intro hle
        exact c2 ⟨rfl, by omega, hle⟩
  unfold room at hr
  have hq : (budget - held) / perJob < least := by
    split at hr
    · omega
    · rw [Nat.min_def] at hr
      split at hr <;> omega
  have := (Nat.div_lt_iff_lt_mul hp).mp hq
  omega

/-- Waiting ends: out of patience, a command starts with at least its smallest count. -/
theorem waiting_ends (held budget perJob want least : Nat) (first : Bool) (hw : least ≤ want) :
    least ≤ jobs held budget perJob want least first false := by
  unfold jobs
  split
  · exact hw
  · split
    · rename_i c
      exact c.2.2
    · simp

/-- No command is given more jobs than it asked for. -/
theorem never_more_than_asked (held budget perJob want least : Nat) (first patient : Bool)
    (hw : least ≤ want) : jobs held budget perJob want least first patient ≤ want := by
  have := room_le_want held budget perJob want
  unfold jobs
  repeat' split
  all_goals omega

/-- Nobody overtakes: while somebody was waiting before it, a patient command waits. -/
theorem no_overtaking (held budget perJob want least : Nat) :
    jobs held budget perJob want least false true = 0 := by
  unfold jobs
  simp

/-- A start that did not fit is one that ran out of patience, with its smallest count. -/
theorem late_is_least (held budget perJob want least : Nat) (first patient : Bool) (hp : 0 < perJob)
    (hs : 0 < jobs held budget perJob want least first patient)
    (h : budget < held + claim budget perJob (jobs held budget perJob want least first patient)) :
    patient = false ∧ jobs held budget perJob want least first patient = least := by
  cases patient with
  | true =>
    have := patient_fits held budget perJob want least first hp hs
    omega
  | false =>
    refine ⟨rfl, ?_⟩
    by_cases c1 : first = true ∧ held = 0
    · have e : jobs held budget perJob want least first false = want := by
        unfold jobs
        rw [ite_eq_left c1]
      have := Nat.min_le_right (want * perJob) budget
      rw [e] at h
      unfold claim at h
      omega
    · by_cases c2 : first = true ∧ 0 < room held budget perJob want ∧ least ≤ room held budget perJob want
      · have e : jobs held budget perJob want least first false
            = jobs held budget perJob want least first true := by
          unfold jobs
          rw [ite_eq_right c1, ite_eq_right c1, ite_eq_left c2, ite_eq_left c2]
        have := patient_fits held budget perJob want least first hp (by rw [← e]; exact hs)
        rw [e] at h
        omega
      · unfold jobs
        rw [ite_eq_right c1, ite_eq_right c2]
        simp

/-- What the ledger holds for one running command. `late`: it started without fitting. -/
structure Claim where
  mb : Nat
  late : Bool

def total : List Claim → Nat
  | [] => 0
  | c :: cs => c.mb + total cs

def lateMB : List Claim → Nat
  | [] => 0
  | c :: cs => (if c.late = true then c.mb else 0) + lateMB cs

theorem total_append (a b : List Claim) : total (a ++ b) = total a + total b := by
  induction a with
  | nil => simp [total]
  | cons c cs ih => simp only [List.cons_append, total, ih]; omega

theorem lateMB_append (a b : List Claim) : lateMB (a ++ b) = lateMB a + lateMB b := by
  induction a with
  | nil => simp [lateMB]
  | cons c cs ih => simp only [List.cons_append, lateMB, ih]; omega

/-- One atomic step of the machine: some command starts by the rule, or some claim goes away (its
command ended, or died and its lease ran out). -/
inductive Step (budget : Nat) : List Claim → List Claim → Prop
  | start (s : List Claim) (perJob want least : Nat) (first patient : Bool) (hp : 0 < perJob)
      (h : 0 < jobs (total s) budget perJob want least first patient) :
      Step budget s
        (⟨claim budget perJob (jobs (total s) budget perJob want least first patient),
          decide (budget < total s +
            claim budget perJob (jobs (total s) budget perJob want least first patient))⟩ :: s)
  | stop (pre post : List Claim) (c : Claim) : Step budget (pre ++ c :: post) (pre ++ post)

inductive Reach (budget : Nat) : List Claim → Prop
  | init : Reach budget []
  | step {s t : List Claim} : Reach budget s → Step budget s t → Reach budget t

/-- However many agents start and end commands, in whatever order, and whoever crashes: the RAM
claimed is never over the budget by more than what the commands that ran out of patience hold. -/
theorem machine_within_budget (budget : Nat) (s : List Claim) (r : Reach budget s) :
    total s ≤ budget + lateMB s := by
  induction r with
  | init => simp [total]
  | step _ st ih =>
    cases st with
    | start perJob want least first patient hp h =>
      simp only [total, lateMB, decide_eq_true_eq]
      split <;> omega
    | stop pre post c =>
      rw [total_append] at ih ⊢
      rw [lateMB_append] at ih ⊢
      simp only [total, lateMB] at ih
      split at ih <;> omega

/-- With nobody out of patience, every command on the machine together fits the one budget. -/
theorem machine_never_over (budget : Nat) (s : List Claim) (r : Reach budget s)
    (h : lateMB s = 0) : total s ≤ budget := by
  have := machine_within_budget budget s r
  omega

end JunkMaxxer.Share
