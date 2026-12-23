/-
Putting a new binary in place on a device that may lose power at any moment (internal/deploy).
Go: internal/rules.InstallNext, which the installer, the rollback and the recovery after a crash
all follow, one action at a time.

Three files matter: cur (the binary that is used), prev (the one before) and staged (the new one,
renamed into that name only after its hash and its self-test passed). `trial` is a marker file:
"cur is being replaced and is not confirmed yet". Each action is one rename, one delete or one
marker, which is what a file system does as a whole or not at all; that is the assumption here.
-/
namespace JunkMaxxer.Install

/-- What a file holds. `junk` is anything unproven: half written, damaged, or not tested. -/
inductive Bin | none | old | new | junk
  deriving DecidableEq, Repr

def Bin.here : Bin → Bool | .none => false | _ => true
def Bin.good : Bin → Bool | .old => true | .new => true | _ => false

structure Disk where
  cur : Bin
  prev : Bin
  staged : Bin
  trial : Bool
  deriving DecidableEq, Repr

/- Actions: 0 nothing left to do, 1 delete prev, 2 set the trial marker, 3 rename cur to prev,
4 rename staged to cur, 5 rename prev to cur, 6 clear the marker, 7 move cur aside, 8 in place:
check that it works. -/

/-- The one decision: what to do next, from which files exist. `fwd` installs; otherwise undo
whatever is unconfirmed. -/
def next (fwd cur prev staged trial : Bool) : Nat :=
  if fwd then
    if staged then
      if trial then (if cur then (if prev then 7 else 3) else 4)
      else (if prev then (if cur then 1 else 5) else 2)
    else (if trial then 8 else 0)
  else
    if prev && !cur then 5
    else if prev && trial then 7
    else if trial then 6
    else 0

def apply (d : Disk) : Nat → Disk
  | 1 => { d with prev := .none }
  | 2 => { d with trial := true }
  | 3 => { d with prev := d.cur, cur := .none }
  | 4 => { d with cur := d.staged, staged := .none }
  | 5 => { d with cur := d.prev, prev := .none }
  | 6 => { d with trial := false }
  | 7 => { d with cur := .none }
  | _ => d

def step (fwd : Bool) (d : Disk) : Disk :=
  apply d (next fwd d.cur.here d.prev.here d.staged.here d.trial)

def steps (fwd : Bool) : Nat → Disk → Disk
  | 0, d => d
  | n + 1, d => steps fwd n (step fwd d)

/-- Everything that can happen, in any order: the staged file is (re)written with anything or
removed, verified, an install step runs, an undo step runs, the new binary is confirmed. A crash is
the trace simply continuing from the disk as it is, with nothing verified any more. -/
inductive Reach (init : Disk) : Disk → Bool → Prop
  | start : Reach init init false
  | write (d v b) : Reach init d v → d.trial = false → Reach init { d with staged := b } false
  | verify (d v) : Reach init d v → d.staged = .new → Reach init d true
  | install (d) : Reach init d true → Reach init (step true d) d.staged.here
  | undo (d v) : Reach init d v → Reach init (step false d) false
  | confirm (d v) : Reach init d v → d.cur.good = true → Reach init { d with trial := false } false
  | crash (d v) : Reach init d v → Reach init d false

def installed (d : Disk) : Bool := d.cur.good || (!d.cur.here && d.prev.good && d.trial)

def inv (d : Disk) (v : Bool) : Bool :=
  installed d && (d.prev.good || !d.prev.here) && (!v || !d.staged.here || d.staged == .new)

theorem reach_inv (init : Disk) (h0 : inv init false = true) :
    ∀ d v, Reach init d v → inv d v = true := by
  intro d v r
  induction r with
  | start => exact h0
  | write d v b _ ht ih =>
    rcases d with ⟨c, p, s, t⟩
    simp only at ht
    subst ht
    revert ih
    cases c <;> cases p <;> cases s <;> cases v <;> cases b <;> decide
  | verify d v _ hs ih =>
    rcases d with ⟨c, p, s, t⟩
    simp only at hs
    subst hs
    revert ih
    cases c <;> cases p <;> cases t <;> cases v <;> decide
  | install d _ ih =>
    rcases d with ⟨c, p, s, t⟩
    revert ih
    cases c <;> cases p <;> cases s <;> cases t <;> decide
  | undo d v _ ih =>
    rcases d with ⟨c, p, s, t⟩
    revert ih
    cases c <;> cases p <;> cases s <;> cases t <;> cases v <;> decide
  | confirm d v _ hg ih =>
    rcases d with ⟨c, p, s, t⟩
    revert ih hg
    cases c <;> cases p <;> cases s <;> cases t <;> cases v <;> decide
  | crash d v _ ih =>
    rcases d with ⟨c, p, s, t⟩
    revert ih
    cases c <;> cases p <;> cases s <;> cases t <;> cases v <;> decide

/-- A device that has JunkMaxxer always keeps a working copy, wherever the power is cut. -/
theorem always_a_working_copy (init : Disk) (h0 : inv init false = true) (d : Disk) (v : Bool)
    (r : Reach init d v) : d.cur.good = true ∨ d.prev.good = true := by
  have := reach_inv init h0 d v r
  revert this
  rcases d with ⟨c, p, s, t⟩
  cases c <;> cases p <;> cases s <;> cases t <;> cases v <;> decide

/-- An unverified or damaged file is never the one in use. -/
theorem never_runs_junk (init : Disk) (h0 : inv init false = true) (d : Disk) (v : Bool)
    (r : Reach init d v) : d.cur ≠ .junk := by
  have := reach_inv init h0 d v r
  revert this
  rcases d with ⟨c, p, s, t⟩
  cases c <;> cases p <;> cases s <;> cases t <;> cases v <;> decide

/-- Recovery works from every reachable state: four steps at most, then nothing is left to do and
the binary in use is a good one. -/
theorem recovery_ends (init : Disk) (h0 : inv init false = true) (d : Disk) (v : Bool)
    (r : Reach init d v) :
    (steps false 4 d).cur.good = true ∧ (steps false 4 d).trial = false ∧
      step false (steps false 4 d) = steps false 4 d := by
  have := reach_inv init h0 d v r
  revert this
  rcases d with ⟨c, p, s, t⟩
  cases c <;> cases p <;> cases s <;> cases t <;> cases v <;> decide

/-- An update goes in, with the old binary kept beside it, in at most four steps. -/
theorem update_lands (p : Bin) (hp : p.good = true ∨ p = .none) :
    steps true 4 ⟨.old, p, .new, false⟩ = ⟨.new, .old, .none, true⟩ := by
  revert hp
  cases p <;> decide

/-- A first install goes in, too. -/
theorem first_install_lands : steps true 2 ⟨.none, .none, .new, false⟩ = ⟨.new, .none, .none, true⟩ := by
  decide

/-- Once in place, further install steps change nothing: the only thing left is the check. -/
theorem in_place_is_stable (n : Nat) : steps true n ⟨.new, .old, .none, true⟩ = ⟨.new, .old, .none, true⟩ := by
  induction n with
  | zero => rfl
  | succ n ih => exact ih

/-- An update interrupted after any number of steps, and then undone, leaves the old binary in
use, not merely some binary. -/
theorem interrupted_update_undone (p : Bin) (hp : p.good = true ∨ p = .none) (n : Nat) :
    (steps false 4 (steps true n ⟨.old, p, .new, false⟩)).cur = .old := by
  match n with
  | 0 | 1 | 2 | 3 => revert hp; cases p <;> decide
  | k + 4 =>
    have split : ∀ a b d, steps true (a + b) d = steps true b (steps true a d) := by
      intro a
      induction a with
      | zero => intro b d; simp [steps]
      | succ a ih => intro b d; rw [Nat.succ_add]; exact ih b _
    rw [Nat.add_comm, split, update_lands p hp, in_place_is_stable]
    decide

end JunkMaxxer.Install
