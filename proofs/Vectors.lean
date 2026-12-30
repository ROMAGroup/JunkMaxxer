/-
Prints test vectors computed by the Lean definitions, one JSON object per line. The Go test
internal/rules TestVectors checks that the Go functions give the same answers, which is what ties
the proofs to the code that actually runs. Regenerate with: lake exe vectors > vectors.jsonl
-/
import JunkMaxxer

open JunkMaxxer

def line (f : String) (ins : List Nat) (out : Nat) : String :=
  "{\"f\":\"" ++ f ++ "\",\"in\":[" ++ ",".intercalate (ins.map toString) ++ "],\"out\":" ++ toString out ++ "}"

def b2n (b : Bool) : Nat := if b then 1 else 0

def main : IO Unit := do
  for c in [0, 1, 2, 3, 4, 8, 24, 64] do
    for r in [0, 255, 256, 1024, 1535, 1536, 4096, 8192, 31866, 65536] do
      for p in [0, 1, 256, 1536, 4096] do
        IO.println (line "jobs" [c, r, p] (Budget.jobs c r p))
  for h in [0, 1, 100, 1023, 1024] do
    for n in [0, 1, 24, 1024] do
      for b in [0, 1, 1024, 1048] do
        IO.println (line "admit" [h, n, b] (b2n (Ledger.admits h n b)))
  for x in [0, 1, 59, 60, 61, 300, 3600, 3601, 100000] do
    for lo in [0, 60] do
      for hi in [10, 60, 3600] do
        IO.println (line "clamp" [x, lo, hi] (Evolve.clamp x lo hi))
  for b in [0, 1, 1000, 10000] do
    for a in [0, 1, 949, 950, 951, 9500, 9501, 10000, 12000] do
      for g in [0, 5, 50, 100] do
        IO.println (line "keep" [b, a, g] (b2n (Evolve.keep b a g)))
  for r in [0, 100, 209, 210, 211, 300, 400] do
    for base in [0, 1, 300] do
      for p in [0, 70, 100] do
        IO.println (line "slow" [r, base, p] (b2n (Evolve.slow r base p)))
  for j in [0, 1, 2, 3, 4, 7, 23, 64, 200] do
    for p in [0, 1, 25, 33, 50, 99, 100, 250] do
      IO.println (line "throttle" [j, p] (Evolve.throttle j p))
  for a in [0, 100] do
    for t in [0, 1, 90] do
      for n in [0, 99, 100, 189, 190, 191] do
        IO.println (line "leaseLive" [a, t, n] (b2n (Lease.live a t n)))
  for m in [0, 1] do
    for a in [0, 1] do
      IO.println (line "agentMayRun" [m, a] (b2n (Switch.agentMayRun (m == 1) (a == 1))))
  for s in [0, 1, 65535, 65536, 65537, 3891200, 4456448, 67108864] do
    for c in [1, 1000, 65536] do
      IO.println (line "chunks" [s, c] (Transfer.chunks s c))
      for i in [0, 1, 2, 59, 60, 67, 68, 1023, 1024] do
        IO.println (line "chunkLen" [s, c, i] (Transfer.chunkLen s c i))
  for s in [0, 1, 65536, 65537] do
    for i in [0, 1, 2] do
      for l in [0, 1, 2, 65535, 65536] do
        for h in [0, 1] do
          IO.println (line "chunkOK" [s, 65536, i, l, h] (b2n (Transfer.chunkOK s 65536 i l (h == 1))))
  for f in [0, 1, 4, 5, 6] do
    for p in [0, 1] do
      for m in [1, 5] do
        IO.println (line "retry" [f, p, m] (Transfer.retry f (p == 1) m))
  -- The two machines below are finite, so these vectors are every input there is.
  for f in [0, 1] do
    for c in [0, 1] do
      for p in [0, 1] do
        for s in [0, 1] do
          for t in [0, 1] do
            IO.println (line "installNext" [f, c, p, s, t] (Install.next (f == 1) (c == 1) (p == 1) (s == 1) (t == 1)))
  for s in [0, 1, 2, 3, 4, 5, 6] do
    for e in [0, 1, 2, 3, 4, 5, 6, 7] do
      IO.println (line "sessionNext" [s, e] (Session.next s e))
  for a in [0, 1] do
    for b in [0, 1] do
      for c in [0, 1] do
        IO.println (line "remoteMay" [a, b, c] (b2n (Remote.may (a == 1) (b == 1) (c == 1))))
        IO.println (line "writeOK" [a, b, c] (b2n (Remote.writeOK (a == 1) (b == 1) (c == 1))))
  for i in [0, 1, 119, 120, 121, 100000] do
    IO.println (line "remotePause" [i] (Remote.pause i))
  for h in [0, 2560, 3584, 4096, 5000] do
    for p in [0, 1, 512, 1536] do
      for w in [1, 3, 8] do
        for l in [1, 3] do
          for f in [0, 1] do
            for i in [0, 1] do
              IO.println (line "shareJobs" [h, 4096, p, w, l, f, i] (Share.jobs h 4096 p w l (f == 1) (i == 1)))
  for b in [1, 4096, 5376] do
    for p in [0, 1, 512, 1536] do
      for n in [0, 1, 3, 4, 8] do
        IO.println (line "shareMB" [b, p, n] (Share.claim b p n))
  for p in [0, 1] do
    for s in [0, 1] do
      for f in [0, 1] do
        for r in [0, 1] do
          for a in [0, 1, 99, 100, 101] do
            IO.println (line "onceNext" [p, s, f, r, a, 100] (Once.next (p == 1) (s == 1) (f == 1) (r == 1) a 100))
  for p in [0, 1] do
    for u in [0, 1] do
      IO.println (line "onceKeep" [p, u] (b2n (Once.keep (p == 1) (u == 1))))
