/-
The working-space ledger, as authoritative/fragment ghost state.

internal/chunk keeps one running total of the space its chunks hold and checks each new claim
against the budget in O(1), instead of re-measuring the scratch folder before every chunk. That
shortcut is only right if the running total always equals the sum of the claims actually held,
under every interleaving of chunks starting and finishing. This file proves it.

The shape is the "contribution counter" of concurrent separation logic (Iris `Auth(Nat, +)`):
`held` is the authoritative element, each running chunk owns one fragment (its claim), and the
only updates are the two local ones below. Each step is atomic in the Go code (one mutex), so an
invariant preserved by every step holds for every interleaving, which is `reach_inv`.
-/
namespace JunkMaxxer.Ledger

/-- Go: internal/rules.Admit. `budget = 0` means the budget is not enforced. -/
def admits (held need budget : Nat) : Bool :=
  if budget = 0 then true else decide (held + need ≤ budget)

theorem admit_sound (held need budget : Nat) (hb : 0 < budget)
    (h : admits held need budget = true) : held + need ≤ budget := by
  unfold admits at h
  split at h
  · omega
  · exact of_decide_eq_true h

/-- `held` is the authoritative total; `claims` are the fragments, one per running chunk. -/
structure State where
  held : Nat
  claims : List Nat

def sum : List Nat → Nat
  | [] => 0
  | x :: xs => x + sum xs

theorem sum_append (a b : List Nat) : sum (a ++ b) = sum a + sum b := by
  induction a with
  | nil =>
    show sum b = 0 + sum b
    omega
  | cons x xs ih =>
    show x + sum (xs ++ b) = x + sum xs + sum b
    omega

/-- One atomic step: a chunk takes a claim that fits, or a chunk gives its own claim back. -/
def Step (budget : Nat) (s t : State) : Prop :=
  (∃ n, s.held + n ≤ budget ∧ t = ⟨s.held + n, n :: s.claims⟩) ∨
  (∃ pre post n, s.claims = pre ++ n :: post ∧ t = ⟨s.held - n, pre ++ post⟩)

/-- The invariant: the running total is exactly the sum of the claims held, and within budget. -/
def Inv (budget : Nat) (s : State) : Prop :=
  s.held = sum s.claims ∧ s.held ≤ budget

theorem step_inv (budget : Nat) (s t : State) (hs : Inv budget s) (st : Step budget s t) :
    Inv budget t := by
  unfold Inv at hs
  obtain ⟨h1, h2⟩ := hs
  rcases st with ⟨n, h, rfl⟩ | ⟨pre, post, n, h, rfl⟩
  · show s.held + n = n + sum s.claims ∧ s.held + n ≤ budget
    exact ⟨by omega, h⟩
  · have e : sum s.claims = sum pre + (n + sum post) := by
      rw [h, sum_append]
      rfl
    have e2 := sum_append pre post
    show s.held - n = sum (pre ++ post) ∧ s.held - n ≤ budget
    exact ⟨by omega, by omega⟩

/-- States reachable from the empty ledger by any sequence of steps, in any order. -/
inductive Reach (budget : Nat) : State → Prop
  | init : Reach budget ⟨0, []⟩
  | step {s t : State} : Reach budget s → Step budget s t → Reach budget t

theorem reach_inv (budget : Nat) (s : State) (r : Reach budget s) : Inv budget s := by
  induction r with
  | init =>
    show (0 : Nat) = sum [] ∧ 0 ≤ budget
    exact ⟨rfl, Nat.zero_le budget⟩
  | step _ st ih => exact step_inv budget _ _ ih st

/-- Under every interleaving the space held never exceeds the budget. -/
theorem never_over (budget : Nat) (s : State) (r : Reach budget s) : s.held ≤ budget :=
  (reach_inv budget s r).2

/-- Under every interleaving the O(1) running total equals a full recount of the claims. -/
theorem total_is_recount (budget : Nat) (s : State) (r : Reach budget s) :
    s.held = sum s.claims :=
  (reach_inv budget s r).1

/-- A claim that `admits` accepts is a legal step, so admitting by the running total is safe. -/
theorem admit_is_step (budget : Nat) (s : State) (n : Nat) (hb : 0 < budget)
    (h : admits s.held n budget = true) : Step budget s ⟨s.held + n, n :: s.claims⟩ :=
  Or.inl ⟨n, admit_sound s.held n budget hb h, rfl⟩

end JunkMaxxer.Ledger
