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

// Run executes argv in dir. Output goes to log, capped at logCap bytes. A timeout stops the command
// and what it started, as far as StopTree can see it.
func Run(dir string, argv []string, env []string, timeout time.Duration, log io.Writer, logCap int64) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := Command(ctx, argv...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out := &capWriter{w: log, left: logCap}
	t, runErr := Time(ctx, cmd, out)
	res := Result{Seconds: t.Wall.Seconds()}
	var exitErr *exec.ExitError
	switch {
	case t.TimedOut:
		res.TimedOut, res.ExitCode = true, -1
	case errors.As(runErr, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case runErr != nil:
		return res, runErr
	}
	return res, nil
}

// leftDelay is how long a child that a command left behind may keep the output open before Time
// stops reading it.
const leftDelay = 5 * time.Second

// Timing is how long a command itself ran, not the children it left behind, nor how long it took
// to stop it at its deadline.
type Timing struct {
	Start        time.Time
	Wall         time.Duration
	TimedOut     bool // ctx's deadline passed while the command still ran
	LeftChildren bool // it exited in time, but a child kept its output open past leftDelay
}

// Time runs cmd, made with Command and ctx, and copies what it prints to out, from one goroutine
// that has ended when Time returns. The error is that of cmd's Start or Wait.
//
// The pipe is ours, not one that exec copies: Wait then returns when the command exits, not when
// the last child it left behind lets go of the output. Otherwise that child's time counts as the
// command's, and a deadline that passes meanwhile turns a finished command into a timeout.
func Time(ctx context.Context, cmd *exec.Cmd, out io.Writer) (Timing, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return Timing{Start: time.Now()}, err
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	var stopped time.Time
	if stop := cmd.Cancel; stop != nil {
		cmd.Cancel = func() error { // Wait returns after it
			stopped = time.Now()
			return stop()
		}
	}
	t := Timing{Start: time.Now()}
	runErr := cmd.Start()
	// One that could not start is an error, however long finding that out took on a busy machine.
	ran := runErr == nil || errors.Is(runErr, context.DeadlineExceeded)
	pw.Close()
	copied := make(chan struct{})
	go func() {
		io.Copy(out, pr)
		close(copied)
	}()
	if runErr == nil {
		runErr = cmd.Wait()
	}
	t.Wall = time.Since(t.Start)
	t.TimedOut = ran && ctx.Err() == context.DeadlineExceeded // later, the command had already ended
	if t.TimedOut && !stopped.IsZero() {
		t.Wall = stopped.Sub(t.Start)
	}
	select {
	case <-copied:
	case <-time.After(leftDelay):
		t.LeftChildren = !t.TimedOut
	}
	pr.Close()
	<-copied
	return t, runErr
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
