package probe

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// These tests use tiny sizes: they check the probes work and clean up, not what the hardware does.

func TestFillIsIncompressibleAndDeterministic(t *testing.T) {
	a, b := make([]byte, 4099), make([]byte, 4099)
	Fill(a, 7)
	Fill(b, 7)
	zeros := 0
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("Fill is not deterministic")
		}
		if a[i] == 0 {
			zeros++
		}
	}
	if zeros > len(a)/20 {
		t.Fatalf("%d zero bytes of %d: not incompressible", zeros, len(a))
	}
}

func TestCPUScale(t *testing.T) {
	r := CPUScale(30 * time.Millisecond)
	if r.SingleMBs <= 0 || r.AllMBs <= 0 || r.Threads < 1 || r.Scaling <= 0 {
		t.Fatalf("%+v", r)
	}
}

func TestSustain(t *testing.T) {
	// A busy shared runner can stall for hundreds of ms, so ask for many samples and need few.
	r := Sustain(600*time.Millisecond, 20*time.Millisecond, 2)
	if len(r.Samples) < 2 || r.FirstMBs <= 0 || r.LastMBs <= 0 {
		t.Fatalf("%+v", r)
	}
	if one := Sustain(20*time.Millisecond, time.Hour, 1); len(one.Samples) != 1 {
		t.Fatalf("an interval longer than the run should give one sample, got %d", len(one.Samples))
	}
}

func TestMemory(t *testing.T) {
	r, err := Memory(2)
	if err != nil || r.SeqGBs <= 0 || r.RandomNs <= 0 || r.SeqNs <= 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Memory(0); err == nil {
		t.Fatal("0 MB accepted")
	}
}

func TestDiskCleansUp(t *testing.T) {
	dir := t.TempDir()
	r, err := Disk(dir, 2, 3)
	if err != nil || r.WriteMBs <= 0 || r.ReadCachedMBs <= 0 || r.FsyncMedianMs < 0 || r.Hint == "" {
		t.Fatalf("%+v %v", r, err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Fatalf("probe left %d file(s) behind", len(left))
	}
	if _, err := Disk(dir, 0, 1); err == nil {
		t.Fatal("0 MB accepted")
	}
	if _, err := Disk(dir+"-missing", 1, 1); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestRatesStayFiniteOnACoarseClock(t *testing.T) {
	if got := secs(0); got != 0.001 {
		t.Fatalf("secs(0) = %v, want the 1 ms floor", got)
	}
	if got := secs(2 * time.Second); got != 2 {
		t.Fatalf("secs(2s) = %v", got)
	}
	r, err := Disk(t.TempDir(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatalf("disk result must encode as JSON: %v (%+v)", err, r)
	}
}
