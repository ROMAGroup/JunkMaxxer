/-
Leases: the single-instance rule of the background service (internal/daemon) and the lock of the
coordination board (internal/coord). Go: internal/rules.LeaseLive.

A holder is replaced only after its lease has run out. Time is whatever clock the holder and the
taker share; the proof says nothing about two machines whose clocks disagree.
-/
namespace JunkMaxxer.Lease

def live (heldAt ttl now : Nat) : Bool := decide (now < heldAt + ttl)

structure Lock where
  owner : Nat
  heldAt : Nat

/-- Take the lock if it is free or its lease has run out; otherwise leave it with its holder. -/
def tryAcquire (ttl now who : Nat) : Option Lock → Option Lock
  | none => some ⟨who, now⟩
  | some l => if live l.heldAt ttl now = true then some l else some ⟨who, now⟩

/-- A live holder keeps the lock. -/
theorem live_holder_keeps (ttl now who : Nat) (l : Lock) (h : live l.heldAt ttl now = true) :
    tryAcquire ttl now who (some l) = some l := by
  show (if live l.heldAt ttl now = true then some l else some ⟨who, now⟩) = some l
  simp [h]

/-- If the lock changed hands, the previous lease had already run out. -/
theorem steal_only_after_expiry (ttl now who : Nat) (l l' : Lock)
    (e : tryAcquire ttl now who (some l) = some l') (hne : l'.owner ≠ l.owner) :
    l.heldAt + ttl ≤ now := by
  by_cases h : live l.heldAt ttl now = true
  · rw [live_holder_keeps ttl now who l h] at e
    cases e
    exact absurd rfl hne
  · unfold live at h
    have h2 : ¬ (now < l.heldAt + ttl) := fun hlt => h (decide_eq_true hlt)
    omega

/-- Whoever holds the lock after an attempt holds a live lease, for any positive lease length. -/
theorem fresh_is_live (ttl now : Nat) (h : 0 < ttl) : live now ttl now = true := by
  unfold live
  exact decide_eq_true (by omega)

end JunkMaxxer.Lease
