/-
Working on another device (internal/remote): who may, when a file may be written, and how often
the device looks for its computer. Go: internal/rules.RemoteMay, WriteOK, RemotePause.
-/
namespace JunkMaxxer.Remote

/- master: JunkMaxxer is switched on there. granted: somebody at the device allowed remote work.
samePair: the computer asking is the one that was allowed. -/

def may (master granted samePair : Bool) : Bool := master && granted && samePair

/-- Switched off on the device means off, whatever was allowed before. -/
theorem off_is_off (g p : Bool) : may false g p = false := by
  cases g <;> cases p <;> rfl

/-- Without the permission given at the device nothing is possible. -/
theorem never_without_grant (m p : Bool) : may m false p = false := by
  cases m <;> cases p <;> rfl

/-- A permission is for one computer: pairing with another one does not hand it on. -/
theorem grant_not_transferable (m g : Bool) : may m g false = false := by
  cases m <;> cases g <;> rfl

theorem needs_all (m g p : Bool) : may m g p = true ↔ m = true ∧ g = true ∧ p = true := by
  cases m <;> cases g <;> cases p <;> decide

/- A file is `some content` or `none` (not there). `seen` is what the writer last saw. -/

def writeOK (there expectNone same : Bool) : Bool :=
  if there then !expectNone && same else expectNone

def put (cur seen new : Option Nat) : Option Nat :=
  if writeOK cur.isSome seen.isNone (cur == seen) then new else cur

/-- The three questions the code asks decide exactly whether the file still is what was seen. -/
theorem writeOK_iff (cur seen : Option Nat) :
    writeOK cur.isSome seen.isNone (cur == seen) = true ↔ cur = seen := by
  cases cur <;> cases seen <;> simp [writeOK]

/-- A change somebody else made meanwhile is never overwritten, nor is a file that appeared. -/
theorem unseen_change_survives (cur seen new : Option Nat) (h : cur ≠ seen) :
    put cur seen new = cur := by
  unfold put
  rw [ite_eq_right]
  intro hw
  exact h ((writeOK_iff cur seen).mp hw)

theorem write_lands (cur new : Option Nat) : put cur cur new = new := by
  unfold put
  rw [ite_eq_left]
  exact (writeOK_iff cur cur).mpr rfl

/-- Undo, which is a write that expects the new content and puts the old one back, restores the
file exactly, including that it was not there. -/
theorem undo_restores (old new : Option Nat) : put (put old old new) new old = old := by
  rw [write_lands, write_lands]

/-- Seconds between two looks for the computer: short while there is work, long when idle. -/
def pause (idle : Nat) : Nat := if idle < 120 then 1 else 10

theorem pause_pos (idle : Nat) : 1 ≤ pause idle := by
  unfold pause
  split <;> decide

theorem pause_le (idle : Nat) : pause idle ≤ 10 := by
  unfold pause
  split <;> decide

/-- Two minutes without work and the device is back to its idle pace. -/
theorem idle_is_slow (idle : Nat) (h : 120 ≤ idle) : pause idle = 10 := by
  unfold pause
  rw [ite_eq_right]
  exact Nat.not_lt.mpr h

end JunkMaxxer.Remote
