/-
Running a check once for everybody who asks. Go: internal/rules.OnceNext and OnceKeep, used by
internal/once (jm once).

Agents repeat checks on files that did not change, and several of them start the same check at the
same moment. Answering from a record saves the run, and is only worth having if the answer is the
one a run would have given. The model below says when that holds.

`f` is the check: it says for every input whether it passes. That is the assumption, and the only
one: the outcome depends on what the key covers. A flaky test, or one that asks the network, is
outside it. The program notices such a check when the same inputs give both answers (`shaky`) and
then never answers from the record.
-/
namespace JunkMaxxer.Once

/-- What to do now: 0 run, 1 reuse the pass on record, 2 wait for the same check that runs now. -/
def next (pass shaky fresh running : Bool) (age maxAge : Nat) : Nat :=
  if fresh = true ∨ shaky = true then 0
  else if pass = true ∧ age < maxAge then 1
  else if running = true then 2
  else 0

/-- Whether a finished run goes on record. -/
def keep (passed unchanged : Bool) : Bool := passed && unchanged

/-- An answer from the record needs a pass on record that is not too old, and neither a caller who
wants a run nor inputs that have given both answers. -/
theorem reuse_iff (pass shaky fresh running : Bool) (age maxAge : Nat) :
    next pass shaky fresh running age maxAge = 1 ↔
      pass = true ∧ age < maxAge ∧ shaky = false ∧ fresh = false := by
  unfold next
  cases pass <;> cases shaky <;> cases fresh <;> cases running <;> simp <;> split <;> simp_all

/-- Nobody waits for a check that is not running. So when its runner ends or dies, waiting ends. -/
theorem waits_only_for_a_runner (pass shaky fresh : Bool) (age maxAge : Nat) :
    next pass shaky fresh false age maxAge ≠ 2 := by
  unfold next
  cases pass <;> cases shaky <;> cases fresh <;> simp <;> split <;> simp

/-- While a check runs, no second copy of it starts, unless the caller asked for a run of its own or
its answers cannot be trusted. -/
theorem no_second_copy (pass shaky fresh : Bool) (age maxAge : Nat)
    (h : next pass shaky fresh true age maxAge = 0) : fresh = true ∨ shaky = true := by
  revert h
  unfold next
  cases pass <;> cases shaky <;> cases fresh <;> simp <;> split <;> simp

/-- One thing that can happen, in any order and from any agent. `run k k' passed`: a run that
started on inputs `k` and found `k'` when it ended. `forget k`: a record is removed. -/
inductive Event where
  | run (k k' : Nat) (passed : Bool)
  | forget (k : Nat)

/-- A run is honest about a check `f` if it reports `f k` whenever its inputs stayed what they were.
What it reports when they changed under it is left open: it can be anything. -/
def honest (f : Nat → Bool) : Event → Prop
  | .run k k' passed => k = k' → passed = f k
  | .forget _ => True

/-- The inputs with a pass on record. -/
def step (s : List Nat) : Event → List Nat
  | .run k k' passed => if keep passed (k == k') = true then k :: s else s
  | .forget k => s.filter (· != k)

def after (es : List Event) : List Nat := es.foldl step []

theorem step_sound (f : Nat → Bool) (s : List Nat) (e : Event) (he : honest f e)
    (h : ∀ k ∈ s, f k = true) : ∀ k ∈ step s e, f k = true := by
  intro x hx
  cases e with
  | run k k' passed =>
    by_cases c : keep passed (k == k') = true
    · have hx' : x ∈ k :: s := by simpa [step, c] using hx
      have c1 : passed = true ∧ k = k' := by simpa [keep] using c
      cases List.mem_cons.mp hx' with
      | inl e1 => rw [e1, ← he c1.2]; exact c1.1
      | inr e2 => exact h x e2
    · have hx' : x ∈ s := by simpa [step, c] using hx
      exact h x hx'
  | forget k =>
    have hx' : x ∈ s.filter (· != k) := hx
    exact h x (List.mem_filter.mp hx').1

theorem fold_sound (f : Nat → Bool) (es : List Event) :
    ∀ s : List Nat, (∀ k ∈ s, f k = true) → (∀ e ∈ es, honest f e) →
      ∀ k ∈ es.foldl step s, f k = true := by
  induction es with
  | nil => intro s hs _ k hk; exact hs k hk
  | cons e es ih =>
    intro s hs he
    exact ih (step s e) (step_sound f s e (he e (List.mem_cons_self ..)) hs)
      (fun x hx => he x (List.mem_cons_of_mem _ hx))

/-- The point: whatever ran before, in any order, on any inputs, and with files changing under some
of the runs, an answer from the record is the answer a run would give now. -/
theorem same_answer (f : Nat → Bool) (es : List Event) (he : ∀ e ∈ es, honest f e) (k : Nat)
    (shaky fresh running : Bool) (age maxAge : Nat)
    (h : next (decide (k ∈ after es)) shaky fresh running age maxAge = 1) : f k = true := by
  have h1 := (reuse_iff _ _ _ _ _ _).mp h
  exact fold_sound f es [] (fun _ hk => absurd hk (List.not_mem_nil)) he k (of_decide_eq_true h1.1)

/-- Why the inputs are read again after a run: without that, a run during which somebody saved a
file puts a pass on record for inputs that fail. -/
theorem without_the_second_look :
    ∃ (f : Nat → Bool) (k k' : Nat) (passed : Bool),
      honest f (.run k k' passed) ∧ keep passed true = true ∧ f k = false :=
  ⟨fun n => n == 1, 0, 1, true, fun h => absurd h (by decide), rfl, rfl⟩

end JunkMaxxer.Once
