/-
Sending JunkMaxxer to another device (internal/deploy): the file is cut into chunks, the receiver
says which it has, and the sender sends the rest. A cable can be pulled at any moment, so these
theorems quantify over every sequence of messages, in any order, with repeats, damage and rubbish
in it. Go: internal/rules.Chunks, ChunkLen, ChunkOK, Retry.
-/
namespace JunkMaxxer.Transfer

/-- Number of chunks of size c that cover size bytes. -/
def chunks (size c : Nat) : Nat := (size + c - 1) / c

/-- Length of chunk i: c, except for the last one. -/
def chunkLen (size c i : Nat) : Nat := min c (size - i * c)

theorem chunks_cover (size c : Nat) (h : 0 < c) : size ≤ chunks size c * c := by
  unfold chunks
  have h1 := Nat.div_add_mod (size + c - 1) c
  have h2 := Nat.mod_lt (size + c - 1) h
  rw [Nat.mul_comm] at h1
  omega

/-- Every chunk that exists starts inside the file. -/
theorem chunk_inside (size c i : Nat) (h : 0 < c) (hi : i < chunks size c) : i * c < size := by
  unfold chunks at hi
  have h1 : (i + 1) * c ≤ size + c - 1 := (Nat.le_div_iff_mul_le h).mp hi
  rw [Nat.succ_mul] at h1
  omega

/-- No chunk is empty, and none is longer than c (the receiver's fixed buffer). -/
theorem chunkLen_bounds (size c i : Nat) (h : 0 < c) (hi : i < chunks size c) :
    0 < chunkLen size c i ∧ chunkLen size c i ≤ c := by
  have := chunk_inside size c i h hi
  unfold chunkLen
  omega

def sumLen (size c : Nat) : Nat → Nat
  | 0 => 0
  | n + 1 => sumLen size c n + chunkLen size c n

theorem sumLen_eq (size c n : Nat) : sumLen size c n = min (n * c) size := by
  induction n with
  | zero => simp [sumLen]
  | succ n ih =>
    unfold sumLen chunkLen
    rw [ih, Nat.succ_mul]
    omega

/-- The chunks are exactly the file: no byte is missing and none is sent twice. -/
theorem chunks_total (size c : Nat) (h : 0 < c) : sumLen size c (chunks size c) = size := by
  rw [sumLen_eq]
  have := chunks_cover size c h
  omega

/-- What the receiver writes to disk: a chunk that exists, has the right length and whose hash is
the one the manifest promised. -/
def chunkOK (size c i len : Nat) (hashOK : Bool) : Bool :=
  decide (i < chunks size c) && decide (len = chunkLen size c i) && hashOK

/-- A chunk as it arrives: where it claims to belong, its length and the hash of its bytes. -/
structure Msg where
  i : Nat
  len : Nat
  digest : Nat

/-- What is on the receiver's disk: the digest of each stored chunk. -/
abbrev Store := Nat → Option Nat

def ok (size c : Nat) (want : Nat → Nat) (m : Msg) : Bool :=
  chunkOK size c m.i m.len (m.digest == want m.i)

def recv (size c : Nat) (want : Nat → Nat) (s : Store) (m : Msg) : Store :=
  if ok size c want m then fun j => if j = m.i then some m.digest else s j else s

def recvAll (size c : Nat) (want : Nat → Nat) (s : Store) (ms : List Msg) : Store :=
  ms.foldl (recv size c want) s

def Sound (size c : Nat) (want : Nat → Nat) (s : Store) : Prop :=
  ∀ i d, s i = some d → d = want i ∧ i < chunks size c

theorem recv_sound (size c : Nat) (want : Nat → Nat) (s : Store) (m : Msg)
    (h : Sound size c want s) : Sound size c want (recv size c want s m) := by
  intro i d e
  unfold recv at e
  split at e
  · rename_i hok
    unfold ok chunkOK at hok
    simp at hok
    by_cases hi : i = m.i
    · simp [hi] at e
      subst hi
      subst e
      exact ⟨hok.2, hok.1.1⟩
    · simp [hi] at e
      exact h i d e
  · exact h i d e

/-- Whatever arrives, only bytes the manifest promised are ever stored. -/
theorem only_promised_bytes (size c : Nat) (want : Nat → Nat) (ms : List Msg) :
    ∀ s, Sound size c want s → Sound size c want (recvAll size c want s ms) := by
  induction ms with
  | nil => intro s h; exact h
  | cons m ms ih => intro s h; exact ih _ (recv_sound size c want s m h)

theorem recv_keeps (size c : Nat) (want : Nat → Nat) (s : Store) (m : Msg) (i : Nat)
    (h : (s i).isSome) : (recv size c want s m i).isSome := by
  unfold recv
  split
  · by_cases hi : i = m.i <;> simp [hi]
    exact h
  · exact h

/-- Nothing that has arrived is ever lost or asked for again. -/
theorem progress_kept (size c : Nat) (want : Nat → Nat) (i : Nat) (ms : List Msg) :
    ∀ s : Store, (s i).isSome → (recvAll size c want s ms i).isSome := by
  induction ms with
  | nil => intro s h; exact h
  | cons m ms ih => intro s h; exact ih _ (recv_keeps size c want s m i h)

/-- A good copy of chunk i anywhere in the traffic is enough, whatever came before or after it. -/
theorem good_chunk_lands (size c : Nat) (want : Nat → Nat) (m : Msg) (ms : List Msg)
    (hm : m ∈ ms) (hok : ok size c want m = true) :
    ∀ s : Store, (recvAll size c want s ms m.i).isSome := by
  induction ms with
  | nil => cases hm
  | cons x xs ih =>
    intro s
    cases hm with
    | head => exact progress_kept size c want m.i xs _ (by unfold recv; simp [hok])
    | tail _ h => exact ih h _

/-- The transfer finishes: once each chunk has got through once, over any number of broken
connections, the receiver has the whole file. -/
theorem finishes (size c : Nat) (want : Nat → Nat) (s : Store) (ms : List Msg)
    (h : ∀ i, i < chunks size c → (s i).isSome ∨ ∃ m, m ∈ ms ∧ m.i = i ∧ ok size c want m = true) :
    ∀ i, i < chunks size c → (recvAll size c want s ms i).isSome := by
  intro i hi
  rcases h i hi with h | ⟨m, hm, rfl, hok⟩
  · exact progress_kept size c want i ms s h
  · exact good_chunk_lands size c want m ms hm hok s

/-- Attempts in a row that brought nothing. A connection that brought at least one chunk resets
the count; reaching max means giving up. -/
def retry (fails : Nat) (progressed : Bool) (max : Nat) : Nat :=
  if progressed then 0 else min (fails + 1) max

/-- Work left: every further attempt lowers it, so reconnecting always ends. -/
def fuel (missing fails max : Nat) : Nat := missing * (max + 1) + (max - fails)

/-- After a connection, fuel has gone down: either chunks arrived, or a failure was counted. -/
theorem retry_ends (missing missing' fails max : Nat) (hf : fails < max)
    (h : missing' ≤ missing) :
    fuel missing' (retry fails (decide (missing' < missing)) max) max < fuel missing fails max := by
  unfold fuel retry
  by_cases hp : missing' < missing
  · simp only [hp, decide_true, ite_true]
    have h1 : (missing' + 1) * (max + 1) ≤ missing * (max + 1) := Nat.mul_le_mul_right _ hp
    rw [Nat.succ_mul] at h1
    omega
  · have he : missing' = missing := by omega
    subst he
    simp only [Nat.lt_irrefl, decide_false]
    simp
    omega

/-- It never gives up on a connection that is still bringing something. -/
theorem retry_patient (fails max : Nat) (h : 0 < max) : retry fails true max < max := by
  unfold retry
  simpa using h

end JunkMaxxer.Transfer
