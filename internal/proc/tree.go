package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Command is exec.CommandContext with one difference: when ctx ends first, what the command started
// is stopped too. Killing only the command leaves its compilers and test programs behind, and they
// keep the RAM and the cores that the next command was promised.
func Command(ctx context.Context, argv ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Cancel = func() error { return StopTree(cmd.Process) }
	return cmd
}

// StopTree ends p, which this process started and has not waited for, and everything below it.
//
// The system's own tools say what is below it, whichever of them is there: taskkill, or ps. With
// neither, only p ends. Out of reach is a program whose own starter had already ended (a daemon
// that detached itself), and on Unix one that was started between looking and ending.
func StopTree(p *os.Process) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// By full path, not what is first on PATH.
	if root := os.Getenv("SystemRoot"); root != "" {
		if exec.CommandContext(ctx, filepath.Join(root, "System32", "taskkill.exe"), "/PID", strconv.Itoa(p.Pid), "/T", "/F").Run() == nil {
			return nil
		}
		return p.Kill()
	}
	below := descendants(processes(ctx), os.Getpid(), p.Pid)
	err := p.Kill() // first, so that it starts nothing more
	for _, pid := range below {
		if c, err := os.FindProcess(pid); err == nil {
			c.Kill()
		}
	}
	return err
}

// processes is a table of process numbers and their parents'.
func processes(ctx context.Context) string {
	for _, ps := range []string{"/bin/ps", "/usr/bin/ps"} {
		for _, args := range [][]string{{"-A", "-o", "pid,ppid"}, {"-o", "pid,ppid"}} { // the second for BusyBox, which shows all anyway
			if out, err := exec.CommandContext(ctx, ps, args...).Output(); err == nil {
				return string(out)
			}
		}
	}
	return ""
}

// descendants lists what is below pid, parents before their children. It is empty unless pid is a
// child of self: a number that has ended may already belong to somebody else.
func descendants(table string, self, pid int) []int {
	children := map[int][]int{}
	ours := false
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		child, err1 := strconv.Atoi(f[0])
		parent, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || child <= 1 || child == parent {
			continue // the heading, or nothing that could be ours
		}
		children[parent] = append(children[parent], child)
		ours = ours || child == pid && parent == self
	}
	if !ours {
		return nil
	}
	var out []int
	seen := map[int]bool{pid: true, self: true}
	for next := []int{pid}; len(next) > 0; next = next[1:] {
		for _, c := range children[next[0]] {
			if !seen[c] {
				seen[c] = true
				out, next = append(out, c), append(next, c)
			}
		}
	}
	return out
}
