package judge

import (
	"junkmaxxer/internal/lab"
	"junkmaxxer/internal/sandbox"
)

// Lab returns the lab for this home, running its commands the way sandbox.json says: directly, or
// each in a container. Every entry point that runs lab experiments (the CLI, the MCP tools, the
// judge) gets its lab here, so there is one answer to "where does judged code run".
func Lab(home string) (lab.Lab, error) {
	l := lab.New(home)
	sb, err := sandbox.Open(home)
	if err != nil {
		return l, err
	}
	if sb.Contained() {
		l.Run = LabRunner(sb)
		l.Where = "container " + sb.Config.Image
	}
	return l, nil
}
