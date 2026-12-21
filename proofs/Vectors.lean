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
    for base in [0, 300] do
      for p in [0, 70, 100] do
        IO.println (line "slow" [r, base, p] (b2n (Evolve.slow r base p)))
  for j in [0, 1, 2, 3, 4, 7, 23, 64] do
    for p in [0, 1, 25, 33, 50, 99, 100, 250] do
      IO.println (line "throttle" [j, p] (Evolve.throttle j p))
  for a in [0, 100] do
    for t in [0, 1, 90] do
      for n in [0, 99, 100, 189, 190, 191] do
        IO.println (line "leaseLive" [a, t, n] (b2n (Lease.live a t n)))
  for m in [0, 1] do
    for a in [0, 1] do
      IO.println (line "agentMayRun" [m, a] (b2n (Switch.agentMayRun (m == 1) (a == 1))))
