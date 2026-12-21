package mcp

import (
	"encoding/json"
	"time"

	"junkmaxxer/internal/report"
	"junkmaxxer/internal/store"
)

// reportTools gives an agent the whole machine's state in one call, in the format built for a
// model's context (internal/report, agent.go). It is read-only apart from the small cursor state
// the deltas need, so it is safe for the agent role.
//
// The format's legend lives in the tool description on purpose: a host shows a description once per
// session, while a result is paid for on every call.
func reportTools() []tool {
	return []tool{{
		Name: "jm_report",
		Description: "Everything JunkMaxxer has recorded on this machine in one compact read-only snapshot: switches, service, declared policy, " +
			"watch samples, findings, corrections, the last hardware test, tune profiles, benchmarks, lab targets and the last check. " +
			"Call it instead of several status tools. The result's last line is @CURSOR: pass that as since on the next call and only the sections " +
			"that changed come back (a bare @CURSOR means nothing changed). Format: " + report.Legend,
		InputSchema: schema(map[string]any{
			"since": prop("string", "the @CURSOR from the last line of an earlier result; returns only sections changed since then"),
			"sections": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "limit the result to these section tags (see the legend); \"all\" also includes the service log tail"},
		}),
		run: runReport,
	}}
}

// runReport returns the payload as plain text. Its last line is the new cursor, so a separate
// cursor field would only repeat it, on every call, in the one place where bytes are counted.
func runReport(args json.RawMessage) (any, error) {
	var a struct {
		Since    string   `json:"since"`
		Sections []string `json:"sections"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	home, err := store.Home()
	if err != nil {
		return nil, err
	}
	// report.Agent leaves the home's location out and scrubs it from any text that mentions it:
	// over MCP that path is withheld (see scrub in tools.go).
	payload, _, err := report.Agent(home, report.Collect(home, time.Now()), report.AgentOptions{Since: a.Since, Sections: a.Sections})
	if err != nil {
		return nil, err
	}
	return scrub(payload, home), nil
}
