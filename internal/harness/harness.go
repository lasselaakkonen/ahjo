// Package harness describes the coding agents ("harnesses") ahjo can run in a
// container, and how each one's host-side login reaches it. It is the single
// table init, update, attach, doctor and `ahjo top` consult, so adding a
// harness doesn't mean editing a hardcoded list in each of them.
package harness

import "strings"

// ID is a harness's stable identifier: its config.toml name and its `ahjo <id>`
// subcommand.
type ID string

const (
	Claude ID = "claude"
	Codex  ID = "codex"
)

// Harness is one row of the registry.
type Harness struct {
	ID     ID
	Name   string // display name
	Binary string // command name, on the host and in containers
	// LaunchArgs are passed when ahjo launches the harness itself. They skip
	// approval prompts: the container is the security boundary.
	LaunchArgs []string
}

var all = []Harness{
	{ID: Claude, Name: "Claude Code", Binary: "claude", LaunchArgs: []string{"--dangerously-skip-permissions"}},
	{ID: Codex, Name: "Codex", Binary: "codex", LaunchArgs: []string{"--dangerously-bypass-approvals-and-sandbox"}},
}

// All returns every harness this binary supports, in display order.
func All() []Harness { return append([]Harness(nil), all...) }

// Get looks a harness up by ID.
func Get(id ID) (Harness, bool) {
	for _, h := range all {
		if h.ID == id {
			return h, true
		}
	}
	return Harness{}, false
}

// Resolve maps config.toml's `harnesses` list onto the registry, in display
// order. Claude is always included. Names this binary doesn't know are
// returned in unknown so the caller can warn; they are never an error, because
// an older binary must tolerate a newer config.
func Resolve(names []string) (enabled []Harness, unknown []string) {
	want := map[ID]bool{Claude: true}
	for _, n := range names {
		if _, ok := Get(ID(n)); !ok {
			unknown = append(unknown, n)
			continue
		}
		want[ID(n)] = true
	}
	for _, h := range all {
		if want[h.ID] {
			enabled = append(enabled, h)
		}
	}
	return enabled, unknown
}

// LaunchScript is the `bash -lc` script that replaces the shell with h. Binary
// and LaunchArgs are compile-time constants without shell metacharacters.
func (h Harness) LaunchScript() string {
	return strings.Join(append([]string{"exec", h.Binary}, h.LaunchArgs...), " ")
}
