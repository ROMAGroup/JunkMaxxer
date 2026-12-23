package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/report"
	"junkmaxxer/internal/store"
	"junkmaxxer/internal/term"
	"junkmaxxer/internal/tui"
)

const (
	uiTick     = time.Second                    // ask the terminal for its size, so a resized window is redrawn
	uiPoll     = 5                              // ticks between looks at whether a record changed
	uiReread   = time.Minute                    // read again anyway: ages move, and a dead service writes nothing
	escapeWait = 50 * time.Millisecond          // a lone Escape and the start of an arrow key are the same byte
	sizeWait   = 150 * time.Millisecond         // how long the first frame waits for the terminal's size
	enterUI    = "\x1b[?1049h\x1b[?25l\x1b[?7l" // the terminal's second screen, no cursor, no line wrap
	leaveUI    = "\x1b[0m\x1b[?7h\x1b[?25h\x1b[?1049l"
	askSize    = "\x1b7\x1b[999;999H\x1b[6n\x1b8"
)

// cmdUI is the report as something to walk through with the keyboard. It reads the same records as
// `jm report`; the only things it can change are the two switches, after a question.
func cmdUI(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	section := fs.String("section", "all", "the section to open first: all, alerts, machine, service, changes, hwtest, bench, tune, lab or check")
	lines := fs.Bool("lines", false, "type a key and press Enter, one screen printed per command: for a terminal without cursor control, or for input from a pipe")
	color := fs.Bool("color", os.Getenv("NO_COLOR") == "", "colour (off when NO_COLOR is set, and always off with -lines)")
	width := fs.Int("width", envSize("COLUMNS", 100), "columns, when the terminal does not tell")
	height := fs.Int("height", envSize("LINES", 30), "rows, when the terminal does not tell")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: jm ui [-section NAME] [-lines] [-color=false] [-width N] [-height N]")
	}
	home, err := store.Home()
	if err != nil {
		return err
	}
	u := &ui{home: home, snaps: make(chan reading, 1)}
	u.m = tui.New(report.Snapshot{}, min(max(*height, 5), 500), min(max(*width, 20), 500), *color)
	if err := u.m.Open(*section); err != nil {
		return err
	}
	u.read() // while the helper below starts, which takes longer
	if !*lines {
		slow := time.AfterFunc(time.Second, func() { fmt.Fprintln(os.Stderr, "jm ui: setting up the keyboard...") })
		restore, err := term.Raw(os.Stdin, os.Stdout)
		slow.Stop()
		if err == nil {
			err = u.screen(restore)
			u.printWrote()
			return err
		}
		if !term.IsDevice(os.Stdin) || !term.IsDevice(os.Stdout) {
			// Not a terminal: someone piped or redirected this. Print the report and be done.
			u.take(<-u.snaps)
			fmt.Print(report.Text(u.m.Snapshot(), report.TextOptions{Width: *width}))
			return nil
		}
		fmt.Fprintf(os.Stderr, "jm ui: single keys are not available here (%v).\nType a key and press Enter instead; ? lists the keys, q quits.\n", err)
	}
	err = u.typed()
	u.printWrote()
	return err
}

func (u *ui) printWrote() {
	if u.wrote != "" {
		fmt.Println(u.wrote)
	}
}

func envSize(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return fallback
}

// reading is one look at the records, with the marks they had just before.
type reading struct {
	snap             report.Snapshot
	records, ledgers uint64
}

type ui struct {
	home    string
	m       *tui.Model
	last    reading
	snaps   chan reading
	reading bool   // one read at a time
	again   bool   // something asked for a read while one was running
	wrote   string // the web page written with e, printed once the screen is given back
	asked   bool   // the person asked for the read, so say when it is done
}

// read collects the records in the background, so a slow disk never holds up a key.
func (u *ui) read() {
	if u.reading {
		u.again = true
		return
	}
	u.reading = true
	prev := u.last
	go func() {
		r := reading{}
		r.records, r.ledgers = report.Stamp(u.home)
		if !prev.snap.Time.IsZero() && r.ledgers == prev.ledgers {
			r.snap = report.Recollect(u.home, time.Now(), prev.snap)
		} else {
			r.snap = report.Collect(u.home, time.Now())
		}
		u.snaps <- r
	}()
}

func (u *ui) take(r reading) {
	u.reading, u.last = false, r
	u.m.SetSnapshot(r.snap)
	if u.again {
		u.again = false
		u.read()
	} else if u.asked {
		u.asked = false
		u.m.Say("records read at " + r.snap.Time.Local().Format("15:04:05"))
	}
}

// stale reports whether the records moved since the last read, or it is time to look anyway.
func (u *ui) stale() bool {
	if u.reading {
		return false
	}
	if time.Since(u.last.snap.Time) >= uiReread {
		return true
	}
	records, ledgers := report.Stamp(u.home)
	return records != u.last.records || ledgers != u.last.ledgers
}

// do carries out what a key asked for and reports whether to stop.
func (u *ui) do(e tui.Effect) (quit bool) {
	switch e {
	case tui.Quit:
		return true
	case tui.Refresh:
		u.asked = true
		u.m.Say("reading...")
		u.read()
	case tui.SetMain, tui.SetAgent:
		want := u.m.Want
		_, _, err := editControl(func(c *control.Control) error {
			if e == tui.SetMain {
				c.Enabled = want
			} else {
				c.Agent.Enabled = want
			}
			return nil
		})
		switch {
		case err != nil:
			u.m.Say("not changed: " + err.Error())
		case e == tui.SetMain:
			u.m.Say("JunkMaxxer is switched " + onOff(want))
		default:
			u.m.Say("the agent is switched " + onOff(want))
		}
		u.read()
	case tui.Export:
		if path, err := saveReportHTML(u.home, "", report.HTML(u.m.Snapshot())); err != nil {
			u.m.Say("not written: " + err.Error())
		} else {
			u.wrote = path
			// A path is recognised by its end, and the whole of it is printed on leaving.
			if room := max(u.m.Cols-50, 12); len(path) > room {
				path = ".." + path[len(path)-room:]
			}
			u.m.Say("written: " + path + "   (full path shown on quit)")
		}
	}
	return false
}

// screen is the full-screen view: single keys, and only the rows that changed are sent.
func (u *ui) screen(restore func() error) (err error) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM, hangup())
	defer func() {
		os.Stdout.WriteString(leaveUI)
		if rerr := restore(); rerr != nil {
			err = errors.Join(err, fmt.Errorf("the terminal could not be put back (%w); run `stty sane` or open a new window", rerr))
		}
	}()
	if _, err := os.Stdout.WriteString(enterUI + askSize); err != nil {
		return err
	}

	input := make(chan []byte)
	go func() {
		defer close(input) // end of input means quit, like q
		for {
			buf := make([]byte, 1024)
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				input <- buf[:n]
			}
			if err != nil {
				return
			}
		}
	}()

	var shown []string
	sized := false
	keys := tui.Decoder{Size: func(rows, cols int) {
		sized = true
		if rows != u.m.Rows || cols != u.m.Cols {
			u.m.Rows, u.m.Cols, shown = rows, cols, nil
		}
	}}
	ready := time.After(sizeWait)
	tick := time.NewTicker(uiTick)
	defer tick.Stop()
	escape := time.NewTimer(time.Hour)
	defer escape.Stop()

	loaded := false
	for ticks := 1; ; {
		var pressed []string
		select {
		case <-stop:
			return nil
		case chunk, ok := <-input:
			if !ok {
				return nil
			}
			pressed = keys.Feed(chunk)
			if keys.Pending() {
				escape.Reset(escapeWait)
			}
		case <-escape.C:
			pressed = keys.Flush()
		case r := <-u.snaps:
			u.take(r)
			loaded = true
		case <-ready:
			ready, sized = nil, true
		case <-tick.C:
			if _, err := os.Stdout.WriteString(askSize); err != nil {
				return err // the terminal is gone
			}
			if ticks++; ticks%uiPoll == 0 && u.stale() {
				u.read()
			}
		}
		for _, k := range pressed {
			e := u.m.Press(k)
			if e == tui.Redraw {
				shown = nil
			}
			if u.do(e) {
				return nil
			}
		}
		if !loaded || !sized {
			continue
		}
		rows := u.m.View()
		if out := tui.Diff(shown, rows); out != "" {
			if _, err := os.Stdout.WriteString(out); err != nil {
				return err
			}
		}
		shown = rows
	}
}

// typed is the view for a terminal that hands over whole lines: print a screen, read a command.
func (u *ui) typed() error {
	u.m.Lines, u.m.Color = true, false
	u.take(<-u.snaps)
	in := bufio.NewScanner(os.Stdin)
	for {
		rows := u.m.View()
		footer := rows[len(rows)-1]
		rows = rows[:len(rows)-1]
		for len(rows) > 0 && rows[len(rows)-1] == "" {
			rows = rows[:len(rows)-1]
		}
		fmt.Print(strings.Join(rows, "\n"), "\n", footer, "\n> ")
		if !in.Scan() {
			fmt.Println()
			return in.Err()
		}
		if u.do(u.m.Command(in.Text())) {
			return nil
		}
		if !u.reading && u.stale() {
			u.read()
		}
		for u.reading {
			u.take(<-u.snaps)
		}
	}
}

// hangup is the signal of a terminal that was closed. syscall.SIGHUP does not exist for js/wasm,
// and this repository has no files per system, so it is made from a signal that every system has.
// Where signals are not numbers (Plan 9) it is that other signal.
func hangup() os.Signal {
	v := reflect.New(reflect.TypeOf(syscall.SIGTERM)).Elem()
	if !v.CanInt() {
		return syscall.SIGTERM
	}
	v.SetInt(1)
	return v.Interface().(os.Signal)
}
