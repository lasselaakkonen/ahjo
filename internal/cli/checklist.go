package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/lasselaakkonen/ahjo/internal/initflow"
)

// checkItem is one row of a checklist.
type checkItem struct {
	label      string
	saved      bool // a key is saved, so `r` applies
	checked    bool
	replaceKey bool // the user wants to enter a new key for a saved one
}

const checklistHint = "↑/↓ move · space select · r replace saved key · enter confirm"

// runChecklist lets the user tick items with the arrow keys and space, and
// returns them as they were on Enter. Ctrl-C returns initflow.ErrAborted, and
// an input that ends early io.EOF; neither returns items.
//
// Deliberately not a Bubble Tea program: that queries the terminal, and a late
// reply (through limactl, say) would be read by the next prompt as part of an
// API key. It also reads ahead. This sends no queries and reads byte by byte.
func runChecklist(in io.Reader, out io.Writer, items []checkItem) ([]checkItem, error) {
	width := 80
	if f, ok := in.(*os.File); ok {
		fd := int(f.Fd())
		if prev, err := term.MakeRaw(fd); err == nil {
			defer func() { _ = term.Restore(fd, prev) }()
		}
		if w, _, err := term.GetSize(fd); err == nil && w > 0 {
			width = w
		}
	}
	items = append([]checkItem(nil), items...)
	cursor := 0
	draw := func() {
		for i, it := range items {
			// \r\n: raw mode turns off the newline translation.
			fmt.Fprintf(out, "\r%s\x1b[K\r\n", truncate(it.row(i == cursor), width-1))
		}
		fmt.Fprintf(out, "\r%s\x1b[K\r\n", truncate("  "+checklistHint, width-1))
	}
	fmt.Fprint(out, "\x1b[?25l")
	defer fmt.Fprint(out, "\x1b[?25h")
	draw()
	for {
		k, err := readKeypress(in)
		if err != nil {
			return nil, err
		}
		it := &items[cursor]
		switch k {
		case "up":
			cursor = max(cursor-1, 0)
		case "down":
			cursor = min(cursor+1, len(items)-1)
		case " ":
			it.checked = !it.checked
			it.replaceKey = false
		case "r":
			if it.saved {
				it.replaceKey = !it.replaceKey
				it.checked = it.checked || it.replaceKey
			}
		case "enter":
			return items, nil
		case "ctrl-c":
			return nil, initflow.ErrAborted
		default:
			continue
		}
		fmt.Fprintf(out, "\x1b[%dA", len(items)+1)
		draw()
	}
}

func (it checkItem) row(current bool) string {
	caret, box, note := " ", "[ ]", ""
	if current {
		caret = "▸"
	}
	if it.checked {
		box = "[x]"
	}
	switch {
	case it.replaceKey:
		note = "  (asks for a new key)"
	case it.saved:
		note = "  (key saved)"
	}
	return "  " + caret + " " + box + " " + it.label + note
}

// truncate keeps a row on one line: a wrapped one would break the redraw.
func truncate(s string, width int) string {
	if r := []rune(s); width > 0 && len(r) > width {
		return string(r[:width])
	}
	return s
}

// readKeypress returns "up", "down", "enter", "ctrl-c", a printable character,
// or "" for anything else, whose bytes it consumes.
func readKeypress(in io.Reader) (string, error) {
	c, err := readByte(in)
	if err != nil {
		return "", err
	}
	switch c {
	case '\r', '\n':
		return "enter", nil
	case 0x03:
		return "ctrl-c", nil
	case 'k', 0x10: // ctrl-p
		return "up", nil
	case 'j', 0x0e: // ctrl-n
		return "down", nil
	case 0x1b:
		// Esc on its own can't be told from the start of a sequence without a
		// timeout, so it does nothing; neither does an unknown sequence.
		if c, err = readByte(in); err != nil || c != '[' && c != 'O' {
			if c == 0x03 {
				return "ctrl-c", nil
			}
			return "", err
		}
		for {
			if c, err = readByte(in); err != nil {
				return "", err
			}
			switch {
			case c == 0x03:
				return "ctrl-c", nil
			case c == 'A':
				return "up", nil
			case c == 'B':
				return "down", nil
			case c >= 0x40 && c <= 0x7e:
				return "", nil
			}
		}
	}
	if c >= 0x20 && c < 0x7f {
		return strings.ToLower(string(rune(c))), nil
	}
	return "", nil
}

func readByte(in io.Reader) (byte, error) {
	b := make([]byte, 1)
	for {
		if n, err := in.Read(b); n > 0 {
			return b[0], nil
		} else if err != nil {
			return 0, err
		}
	}
}
