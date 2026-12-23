// Package term borrows single-key input from the terminal.
//
// A terminal normally hands a program whole lines, after Enter. Turning that off is a different
// system call on every OS, and this toolkit has no OS-specific code and no dependencies, so it is
// done the way internal/autostart starts services: with a program the machine already has, chosen
// by trying it. stty does it on Unix terminals and in Git Bash; Windows PowerShell does it for a
// Windows console. The helper runs once to change the mode and once to put it back; nothing stays
// resident in between.
//
// Where neither works (no helper, a locked-down PowerShell, a pipe) Raw returns an error and has
// changed nothing, and the caller falls back to reading lines.
package term

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// helper is one way of changing the mode. set prints the state that restore needs.
type helper struct {
	name    string
	console bool // works only on a console device, not on a pseudo-terminal that looks like a pipe
	set     [][]string
	saved   *regexp.Regexp // what a believable saved state looks like
	restore func(state string) []string
}

// The .NET Framework's own console class already holds these three Windows calls; reaching them by
// reflection avoids compiling C# at run time (Add-Type), which is slower and trips antivirus.
// Output is changed first: a console too old for ANSI sequences refuses there, with input untouched.
const psHead = `$ErrorActionPreference='Stop'
$t=[Console].Assembly.GetType('Microsoft.Win32.Win32Native')
$f=[Reflection.BindingFlags]'NonPublic,Public,Static'
$h=$t.GetMethod('GetStdHandle',$f);$q=$t.GetMethod('GetConsoleMode',$f);$s=$t.GetMethod('SetConsoleMode',$f)
$i=$h.Invoke($null,@(-10));$o=$h.Invoke($null,@(-11))
`

// Input: Ctrl+C handling, line input, echo, mouse events and insert mode off (0x37), arrow keys as
// ANSI sequences on (0x200). Quick-edit (selecting text with the mouse) is left as the user has it.
// Output: ANSI sequences on (0x4), with processed output (0x1).
const psSet = psHead + `$a=@($i,0);$b=@($o,0)
if(-not $q.Invoke($null,$a) -or -not $q.Invoke($null,$b)){exit 3}
if(-not $s.Invoke($null,@($o,($b[1] -bor 5)))){exit 4}
if(-not $s.Invoke($null,@($i,(($a[1] -band -bnot 0x37) -bor 0x200)))){[void]$s.Invoke($null,@($o,$b[1]));exit 5}
[Console]::Error.Write("$($a[1]) $($b[1])")`

func powershell(script string) []string {
	return []string{"powershell", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script}
}

var helpers = []helper{
	{
		name: "powershell", console: true,
		set:   [][]string{powershell(psSet)},
		saved: regexp.MustCompile(`^\d+ \d+$`),
		restore: func(state string) []string {
			in, out, _ := strings.Cut(state, " ")
			return powershell(psHead + "[void]$s.Invoke($null,@($i," + in + "));[void]$s.Invoke($null,@($o," + out + "))")
		},
	},
	{
		name:    "stty",
		set:     [][]string{{"stty", "-g"}, {"stty", "-icanon", "-echo", "-isig", "-ixon", "-icrnl", "min", "1", "time", "0"}},
		saved:   regexp.MustCompile(`^[0-9A-Za-z:=]+$`),
		restore: func(state string) []string { return []string{"stty", state} },
	},
}

// helperTimeout bounds one helper run. PowerShell takes a third of a second on a fast machine and
// several seconds on a slow one that has not started it since boot.
const helperTimeout = 20 * time.Second

// IsDevice reports whether f is a character device: a console or terminal, but also the null
// device, and not Git Bash's terminal, which reaches a Windows program as a pipe.
func IsDevice(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// Raw switches the terminal behind in and out to single-key input and returns the function that
// puts it back. After an error the terminal is as it was.
func Raw(in, out *os.File) (restore func() error, err error) {
	if t := os.Getenv("TERM"); t == "dumb" {
		return nil, errors.New("TERM=dumb: this terminal has no cursor control")
	}
	device := IsDevice(in) && IsDevice(out)
	var tried []string
	for _, h := range helpers {
		if h.console && !device {
			continue
		}
		if _, err := exec.LookPath(h.set[0][0]); err != nil {
			continue
		}
		// stty looks only at its input, so ask it about the output too: with the output sent to a
		// file, a full-screen view would write escape codes there.
		if !h.console {
			if _, err := run(out, out, h.set[0]); err != nil {
				tried = append(tried, h.name+": the output is not a terminal")
				continue
			}
		}
		state, err := run(in, out, h.set[0])
		if err == nil && !h.saved.MatchString(state) {
			err = fmt.Errorf("unexpected saved state %q", state)
		}
		back := func() error { _, err := run(in, out, h.restore(state)); return err }
		if err == nil && len(h.set) > 1 {
			if _, err = run(in, out, h.set[1]); err != nil {
				_ = back() // a mode set in part is put back
			}
		}
		if err != nil {
			tried = append(tried, h.name+": "+err.Error())
			continue
		}
		return back, nil
	}
	if len(tried) == 0 {
		return nil, errors.New("neither stty nor powershell can set up this terminal")
	}
	return nil, errors.New(strings.Join(tried, "; "))
}

// run gives a helper the real terminal. A console helper must also hold the real output, so the
// saved state may come back on either stream.
func run(in, out *os.File, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &stdout, &stderr
	if argv[0] == "powershell" {
		cmd.Stdout = out
	}
	err := cmd.Run()
	text := strings.TrimSpace(stdout.String() + stderr.String())
	if err != nil {
		if first, _, _ := strings.Cut(text, "\n"); first != "" {
			return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(first))
		}
		return "", err
	}
	return text, nil
}
