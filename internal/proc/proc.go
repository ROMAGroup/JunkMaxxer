package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"
)

type Result struct {
	ExitCode int
	TimedOut bool
	Seconds  float64
}

// Run executes argv in dir. Output goes to log, capped at logCap bytes. A timeout kills the command
// process; any children it started are not guaranteed to be killed, so commands must not rely on
// background children being reaped.
func Run(dir string, argv []string, env []string, timeout time.Duration, log io.Writer, logCap int64) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out := &capWriter{w: log, left: logCap}
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = 5 * time.Second

	start := time.Now()
	runErr := cmd.Run()
	res := Result{Seconds: time.Since(start).Seconds()}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		res.TimedOut, res.ExitCode = true, -1
	case errors.As(runErr, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case errors.Is(runErr, exec.ErrWaitDelay) && cmd.ProcessState != nil:
		// The command exited; a child it left behind kept the output pipe open past WaitDelay.
		res.ExitCode = cmd.ProcessState.ExitCode()
	case runErr != nil:
		return res, runErr
	}
	return res, nil
}

type capWriter struct {
	w    io.Writer
	left int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.left > 0 {
		k := min(int64(len(p)), c.left)
		c.w.Write(p[:k])
		c.left -= k
	}
	return len(p), nil
}
