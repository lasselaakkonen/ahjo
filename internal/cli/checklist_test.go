package cli

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/initflow"
)

func TestChecklistKeys(t *testing.T) {
	for _, tc := range []struct {
		name, pressed, want string // want: x ticked, r replace key, - neither
		err                 error
	}{
		{"enter alone", "\r", "x--", nil},
		{"space toggles", " \x1b[B \r", "-x-", nil},
		{"application mode arrows", "\x1bOB\x1bOB\x1bOA \r", "xx-", nil},
		{"stops at both ends", "\x1b[A\x1b[B\x1b[B\x1b[B\x1b[B \r", "x-x", nil},
		{"j and k", "jjk \r", "xx-", nil},
		{"r only on a saved key", "rjr\r", "r--", nil},
		{"r twice", "rr\r", "x--", nil},
		{"unknown sequences", "\x1b[3~\x1b[1;5Cz \r", "---", nil},
		{"ctrl-c", " \x03", "", initflow.ErrAborted},
		{"ctrl-c after esc", "\x1b\x03", "", initflow.ErrAborted},
		{"input ends", " ", "", io.EOF},
	} {
		in := strings.NewReader(tc.pressed + "rest")
		if tc.err == io.EOF {
			in = strings.NewReader(tc.pressed)
		}
		var out bytes.Buffer
		got, err := runChecklist(in, &out, []checkItem{{label: "a", saved: true, checked: true}, {label: "b"}, {label: "c"}})
		var marks string
		for _, it := range got {
			switch {
			case it.replaceKey:
				marks += "r"
			case it.checked:
				marks += "x"
			default:
				marks += "-"
			}
		}
		if marks != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: got %q, %v; want %q, %v", tc.name, marks, err, tc.want, tc.err)
		}
		// Whatever follows belongs to the next prompt.
		if tc.err != io.EOF && in.Len() != len("rest") {
			t.Errorf("%s: read %d bytes too many", tc.name, len("rest")-in.Len())
		}
		if !strings.HasSuffix(out.String(), "\x1b[?25h") {
			t.Errorf("%s: cursor left hidden", tc.name)
		}
	}
}
