package tui

import (
	"strconv"
	"strings"
)

// Decoder turns the bytes a terminal sends into key names: a printable character is itself, the
// rest are "up", "enter", "ctrl-c" and so on. A terminal's answer to a size query arrives in the
// same stream and is reported through Size.
type Decoder struct {
	buf []byte
	// Size is called with the terminal's rows and columns when it answers a query.
	Size func(rows, cols int)
}

// Pending reports whether the bytes so far may be the start of a longer sequence. A lone Escape
// key press looks like that; the caller waits a moment for the rest and then calls Flush.
func (d *Decoder) Pending() bool { return len(d.buf) > 0 }

// Flush gives up waiting: a held Escape was the Escape key.
func (d *Decoder) Flush() []string {
	b := d.buf
	d.buf = nil
	if len(b) == 1 && b[0] == 0x1b {
		return []string{"esc"}
	}
	return nil // half of a sequence nobody will finish
}

// maxSeq bounds a sequence. Nothing a keyboard sends is this long.
const maxSeq = 64

// Feed decodes a chunk. Unknown sequences are dropped whole, so an unusual key never types its own
// tail into the program as commands.
func (d *Decoder) Feed(chunk []byte) []string {
	d.buf = append(d.buf, chunk...)
	var out []string
	for len(d.buf) > 0 {
		key, n := d.next()
		if n == 0 {
			if len(d.buf) > maxSeq {
				d.buf = nil
			}
			break
		}
		d.buf = d.buf[n:]
		if key != "" {
			out = append(out, key)
		}
	}
	return out
}

var control = map[byte]string{0x02: "pgup", 0x03: "ctrl-c", 0x04: "ctrl-d", 0x06: "pgdn", 0x08: "backspace", 0x09: "tab",
	0x0a: "enter", 0x0c: "ctrl-l", 0x0d: "enter", 0x0e: "down", 0x10: "up", 0x7f: "backspace"}

var final = map[byte]string{'A': "up", 'B': "down", 'C': "right", 'D': "left", 'H': "home", 'F': "end", 'Z': "shift-tab"}

var tilde = map[string]string{"1": "home", "7": "home", "4": "end", "8": "end", "5": "pgup", "6": "pgdn"}

// next decodes one key from the buffer and says how many bytes it took; 0 means it needs more.
func (d *Decoder) next() (string, int) {
	b := d.buf
	switch {
	case b[0] != 0x1b:
		if b[0] >= 0x20 && b[0] < 0x7f {
			return string(b[0]), 1
		}
		return control[b[0]], 1 // bytes above 0x7f have no meaning here and give ""
	case len(b) == 1:
		return "", 0
	case b[1] == 0x1b:
		return "esc", 1
	case b[1] == 'O': // arrow and Home/End keys in application mode
		if len(b) < 3 {
			return "", 0
		}
		return final[b[2]], 3
	case b[1] != '[':
		return "", 2 // Alt + key
	}
	for i := 2; i < len(b); i++ {
		if b[i] < 0x40 || b[i] > 0x7e {
			continue // still parameters
		}
		params, _, _ := strings.Cut(string(b[2:i]), ";")
		switch b[i] {
		case 'R':
			d.size(string(b[2:i]))
			return "", i + 1
		case '~':
			return tilde[params], i + 1
		}
		return final[b[i]], i + 1
	}
	return "", 0
}

func (d *Decoder) size(params string) {
	r, c, ok := strings.Cut(params, ";")
	rows, err1 := strconv.Atoi(r)
	cols, err2 := strconv.Atoi(c)
	// Shift+F3 has the shape of an answer from row 1; no usable terminal has one row.
	if ok && err1 == nil && err2 == nil && rows > 1 && cols > 1 && d.Size != nil {
		d.Size(rows, cols)
	}
}
