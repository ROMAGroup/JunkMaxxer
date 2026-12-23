/-
The order of a deploy conversation as the receiving device enforces it (internal/deploy). Go:
internal/rules.SessionNext. Whoever is on the other end of the cable may send anything; nothing
counts until they have proved that they know the pairing code.
-/
namespace JunkMaxxer.Session

/- States: 0 connected, 1 the other side is proved, 2 a manifest was accepted, 3 the whole file is
here and its hash is right, 4 installed, 5 closed.
Events: 1 good proof, 2 bad proof, 3 manifest, 4 chunk, 5 complete, 6 installed; anything else is
not part of the protocol. -/

def next (s e : Nat) : Nat :=
  match s, e with
  | 0, 1 => 1
  | 1, 3 => 2
  | 2, 4 => 2
  | 2, 5 => 3
  | 3, 6 => 4
  | _, _ => 5

def run (s : Nat) (es : List Nat) : Nat := es.foldl next s

theorem next_closed (e : Nat) : next 5 e = 5 := by
  unfold next
  split <;> simp_all

/-- Once closed, always closed. -/
theorem closed_stays (es : List Nat) : run 5 es = 5 := by
  induction es with
  | nil => rfl
  | cons e es ih => show run (next 5 e) es = 5; rw [next_closed]; exact ih

theorem first_step (e : Nat) (h : next 0 e ≠ 5) : e = 1 := by
  unfold next at h
  split at h <;> simp_all

/-- Nothing is accepted, stored or installed unless the very first thing the other side did was to
prove itself. -/
theorem proof_comes_first (e : Nat) (es : List Nat) (h : run 0 (e :: es) ≠ 5) : e = 1 := by
  apply first_step
  intro h5
  apply h
  show run (next 0 e) es = 5
  rw [h5]
  exact closed_stays es

/-- Events 4 (chunk) are accepted only while a manifest is in force. -/
theorem chunk_needs_manifest (s : Nat) (h : next s 4 ≠ 5) : s = 2 := by
  unfold next at h
  split at h <;> simp_all

/-- Installing is only possible from the state in which the whole file was verified. -/
theorem install_needs_complete (s : Nat) (h : next s 6 ≠ 5) : s = 3 := by
  unfold next at h
  split at h <;> simp_all

end JunkMaxxer.Session
