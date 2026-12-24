package report

import (
	"fmt"
	"os"
	"time"

	"junkmaxxer/internal/share"
	"junkmaxxer/internal/watch"
)

// Situation is what an agent needs to know about the machine as it is now, next to the declared
// budgets: who else is using the RAM, whether jobs are being held back, whether the machine is
// slower than usual, what the service has found, and what was measured before. An agent that is
// not told plans as if it were alone on a healthy machine.
//
// Everything comes from JunkMaxxer's own records. Nothing is probed for it, so it costs a few
// small file reads, and Unknown says what those records cannot tell.
type Situation struct {
	Time     time.Time `json:"time"`
	Service  string    `json:"background_service"`
	RAM      *RAMUse   `json:"shared_ram,omitempty"`
	Throttle string    `json:"job_throttle,omitempty"`
	Speed    *Speed    `json:"speed_now,omitempty"`
	Findings []Finding `json:"open_findings,omitempty"`
	Measured []string  `json:"measured_by_hardware_test,omitempty"`
	Tuned    []string  `json:"measured_best_job_counts,omitempty"`
	Unknown  []string  `json:"not_known"`
}

// RAMUse is the budget that all commands run through JunkMaxxer share.
type RAMUse struct {
	BudgetMB int64     `json:"budget_mb"`
	HeldMB   int64     `json:"held_mb"`
	FreeMB   int64     `json:"free_mb"`
	Commands []RAMUser `json:"commands,omitempty"`
}

// RAMUser is one command in the shared budget.
type RAMUser struct {
	What    string `json:"what"`
	Jobs    int    `json:"jobs"`
	MB      int64  `json:"mb,omitempty"`
	Waiting bool   `json:"waiting,omitempty"`
	Seconds int64  `json:"for_seconds"`
}

// Speed compares the service's newest sample with this machine's usual.
type Speed struct {
	AgeMin       int64   `json:"sample_age_minutes"`
	HashMBs      float64 `json:"one_thread_hash_mb_s"`
	UsualMBs     float64 `json:"usual_hash_mb_s"`
	SyncMs       float64 `json:"synced_write_ms"`
	UsualSyncMs  float64 `json:"usual_synced_write_ms"`
	UsualSamples int     `json:"usual_from_samples"`
}

const maxTuned = 12

// Now collects the situation. Like Collect it never fails: what cannot be read is named in Unknown.
func Now(home string, now time.Time) Situation {
	s := Snapshot{Time: now, Home: home}
	s.collectControl(now)
	s.collectService(now)
	s.collectPolicy()
	s.collectWatch()
	s.collectHwtest()
	s.collectTune()

	out := Situation{Time: now.UTC(), Service: "not running: the speed and the findings are not being updated"}
	switch { // what a service found that no longer looks may be long gone
	case !s.Switches.Enabled:
		out.Service = "JunkMaxxer is switched off (jm on): the speed and the findings are not being updated"
	case s.Service.Alive:
		out.Service = s.Service.State
		out.Findings = s.Service.Findings
	}
	if s.Policy != nil {
		use := RAMUse{BudgetMB: s.Policy.JobRAMMB}
		es, err := share.List(home)
		if err != nil {
			s.problem("the list of running commands", err)
		}
		for _, e := range es {
			use.HeldMB += e.MB
			use.Commands = append(use.Commands, RAMUser{e.What, e.Jobs, e.MB, e.Waiting, max(0, int64(now.Sub(e.Since).Seconds()))})
		}
		use.FreeMB = max(0, use.BudgetMB-use.HeldMB)
		out.RAM = &use
	}
	if t := s.Switches.Throttle; t != nil {
		out.Throttle = fmt.Sprintf("jobs are held to %d%% for %d more minutes: %s", t.JobsPct, int64(t.Until.Sub(now).Minutes())+1, t.Why)
	}
	if w := s.Watch; w.Samples > 0 && w.Last != nil {
		out.Speed = &Speed{int64(now.Sub(*w.Last).Minutes()), round1(w.CPU.Last), round1(w.CPU.Median), round1(w.Fsync.Last), round1(w.Fsync.Median), len(w.CPU.Points)}
	}
	if h := s.Hwtest; h != nil {
		out.Measured = append(out.Measured, fmt.Sprintf("tested %s on %d logical CPUs", h.Finished.Format("2006-01-02"), h.CPUs))
		for _, p := range h.Phases {
			for _, m := range p.Key {
				out.Measured = append(out.Measured, fmt.Sprintf("%s %s: %.4g %s", p.Name, m.Name, m.Value, m.Unit))
			}
		}
		if h.Recommend.MaxUseful > 0 {
			out.Measured = append(out.Measured, fmt.Sprintf("more than %d parallel jobs brought nothing", h.Recommend.MaxUseful))
		}
		out.Measured = append(out.Measured, h.Findings...)
	}
	for i, t := range s.Tune {
		if i == maxTuned {
			out.Tuned = append(out.Tuned, fmt.Sprintf("%d more: jm report", len(s.Tune)-i))
			break
		}
		out.Tuned = append(out.Tuned, fmt.Sprintf("%s: %d jobs, %.4g s, %d MB per job (measured %s with %d logical CPUs)", t.Name, t.Jobs, t.WallSec, t.PerJobMB, t.Time.Format("2006-01-02"), t.CPUs))
	}

	out.Unknown = append(out.Unknown, "How much memory is available this second, and what programs started without jm are using: JunkMaxxer does not read either.")
	if s.Policy == nil {
		out.Unknown = append(out.Unknown, "The RAM budget: no usable policy.json, so governed commands get one job.")
	}
	if s.Hwtest == nil {
		out.Unknown = append(out.Unknown, "Memory, disk and heat limits: the hardware test has not been run (jm hwtest).")
	}
	for _, p := range s.Problems {
		out.Unknown = append(out.Unknown, "Could not be read: "+p)
	}
	out.scrub(home)
	return out
}

func round1(x float64) float64 { return float64(int64(x*10+0.5)) / 10 }

// scrub takes the private folders out of every text: their paths usually hold the user's name.
func (s *Situation) scrub(home string) {
	user, _ := os.UserHomeDir()
	fix := func(p *string) {
		// The log folder by itself: Windows may spell it with a shortened user name.
		*p = ScrubPath(ScrubPath(ScrubPath(*p, watch.LogDir(), "LOGS"), home, "JM_HOME"), user, "HOME")
	}
	fix(&s.Service)
	fix(&s.Throttle)
	for i := range s.Findings {
		fix(&s.Findings[i].Subject)
		fix(&s.Findings[i].Summary)
		fix(&s.Findings[i].Cause)
	}
	for _, list := range [][]string{s.Measured, s.Tuned, s.Unknown} {
		for i := range list {
			fix(&list[i])
		}
	}
}
