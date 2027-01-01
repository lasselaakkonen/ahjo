package harness

import (
	"slices"
	"testing"
)

func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      []string
		enabled []ID
		unknown []string
	}{
		{"missing key means only Claude", nil, []ID{Claude}, nil},
		{"Claude can't be left out", []string{"codex"}, []ID{Claude, Codex}, nil},
		{"display order, no duplicates", []string{"codex", "claude", "codex"}, []ID{Claude, Codex}, nil},
		{"all", []string{"opencode", "agy", "codex"}, []ID{Claude, Codex, Agy, Opencode}, nil},
		{"unknown is reported, not fatal", []string{"nope", "codex"}, []ID{Claude, Codex}, []string{"nope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enabled, unknown := Resolve(tc.in)
			var ids []ID
			for _, h := range enabled {
				ids = append(ids, h.ID)
			}
			if !slices.Equal(ids, tc.enabled) || !slices.Equal(unknown, tc.unknown) {
				t.Errorf("Resolve(%v) = %v, %v; want %v, %v", tc.in, ids, unknown, tc.enabled, tc.unknown)
			}
		})
	}
}

func TestLaunchScripts(t *testing.T) {
	for id, want := range map[ID]string{
		Agy:      "exec agy --dangerously-skip-permissions",
		Opencode: "exec opencode --standalone --auto",
	} {
		if h, _ := Get(id); h.LaunchScript() != want {
			t.Errorf("%s: %q, want %q", id, h.LaunchScript(), want)
		}
	}
}
