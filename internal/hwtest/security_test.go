package hwtest

import "testing"

// Pressure phases make the machine stutter, so they run only when they were asked for. This looks
// at the plan and runs nothing.
func TestPressureIsOffUnlessAllowed(t *testing.T) {
	cfg := tiny(t)
	cfg.PressureMaxMB = 1 << 20 // far more than the budget, so that nothing else skips them
	for _, only := range [][]string{nil, {"ramknee", "oversub"}} {
		cfg.Only = only
		phases, err := Plan(cfg)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range phases {
			if p.Pressure {
				n++
				if p.Skip == "" {
					t.Errorf("%s would run without -allow-pressure (only %v)", p.Name, only)
				}
			}
		}
		if n != 2 {
			t.Fatalf("%d pressure phases, want 2", n)
		}
	}
}
