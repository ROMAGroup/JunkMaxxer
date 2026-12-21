package hwtest

import "testing"

// The fill cost per step recorded by the first real run of the ramp (32 GB laptop, NVMe pagefile,
// 2026-12-21, 256 MB steps). Revisits stayed fast the whole way, so the original rule saw nothing
// and the ramp went on to hold 31.7 GB while the OS pushed other programs into the pagefile.
var recordedFills = []float64{0.9, 1.0, 1.0, 0.9, 0.9, 1.0, 1.0, 1.0, 0.9, 1.0, 1.0, 1.0, 0.9, 0.9, 1.0, 1.0, 1.0, 1.1, 1.0, 0.9,
	0.9, 0.9, 1.0, 1.0, 1.0, 1.0, 0.9, 1.5, 1.7, 2.4, 2.6, 2.0, 2.4, 1.4, 1.4, 1.8}

func firstKnee(ratios []float64, factor float64) int {
	for n := 1; n <= len(ratios); n++ {
		if gradualKnee(ratios[:n], factor) {
			return n - sustainSteps // index of the first step of the streak
		}
	}
	return -1
}

func TestGradualKneeFindsTheRecordedOne(t *testing.T) {
	at := firstKnee(recordedFills, 1.3)
	if at != 27 { // step 28, the first at 1.5: 27 steps x 256 MB = 6912 MB were held before it
		t.Fatalf("knee at index %d, want 27", at)
	}
}

func TestGradualKneeIgnoresNoiseAndShortRuns(t *testing.T) {
	steady := []float64{1, 1.1, 0.9, 1, 1, 1.05, 1.2, 0.95, 1.25, 1, 1.1, 1}
	if at := firstKnee(steady, 1.3); at != -1 {
		t.Fatalf("steady cost reported a knee at %d", at)
	}
	burst := []float64{1, 1, 1, 1, 1, 1, 1, 3, 3, 1, 1, 4, 1, 1}
	if at := firstKnee(burst, 1.3); at != -1 {
		t.Fatalf("one- and two-step bursts are another program's noise, not a knee (got %d)", at)
	}
	if gradualKnee([]float64{1, 1, 9, 9, 9}, 1.3) {
		t.Fatal("too few steps to know what normal is")
	}
}
