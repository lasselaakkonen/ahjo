package top

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/registry"
)

// The rows are made up, to keep the picker independent of the registry.
var (
	rowClaude = Harness{ID: harness.Claude, Name: "Claude Code", LoggedIn: true}
	rowFoo    = Harness{ID: "foo", Name: "Foo", LoggedIn: true}
	rowBar    = Harness{ID: "bar", Name: "Bar"}
)

func pickerSnapshot(last harness.ID, rows ...Harness) Snapshot {
	return Snapshot{
		Repos: []registry.Repo{{Name: "r", Aliases: []string{"me/r"}}},
		Branches: []registry.Branch{
			{Repo: "r", Slug: "one", Aliases: []string{"me/r@one"}},
			{Repo: "r", Slug: "two", Aliases: []string{"me/r@two"}},
		},
		Harnesses:   rows,
		LastHarness: last,
	}
}

// newPickerModel returns a model focused on container me/r@one, with one
// terminal whose launches are recorded in ran.
func newPickerModel(t *testing.T, snap Snapshot) (m *model, ran *[][]string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // the first snapshot restores the saved selection
	m, ran = newTestModel(t), &[][]string{}
	m.deps.ResolveContainerName = func(br *registry.Branch) (string, error) { return br.Slug, nil }
	m.deps.Terminals = func() []Terminal {
		return []Terminal{{Name: "Term", Run: func(argv []string, _ bool) error {
			*ran = append(*ran, argv[1:])
			return nil
		}}}
	}
	m.Update(tea.WindowSizeMsg{Width: 200, Height: 40})
	m.Update(snapshotMsg{snap: snap})
	m.setFocus(focusContainers)
	return m, ran
}

func press(m *model, keys ...rune) {
	for _, k := range keys {
		m.Update(tea.KeyPressMsg{Code: k, Text: textOf(k)})
	}
}

func textOf(k rune) string {
	if k >= ' ' && k <= '~' {
		return string(k)
	}
	return ""
}

func assertMode(t *testing.T, m *model, want inputMode) {
	t.Helper()
	if m.inputMode != want {
		t.Fatalf("input mode = %d, want %d", m.inputMode, want)
	}
}

func TestHarnessPickerStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		last harness.ID
		want harness.ID
	}{
		{"unset", "", harness.Claude},
		{"claude", harness.Claude, harness.Claude},
		{"last used", "bar", "bar"},
		{"no longer enabled", harness.Codex, harness.Claude},
		{"unknown", "zzz", harness.Claude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Claude isn't first, so falling back to row 0 would show.
			m, _ := newPickerModel(t, pickerSnapshot(tc.last, rowFoo, rowClaude, rowBar))
			press(m, 'a')
			assertMode(t, m, inputHarness)
			if got := m.harnessPickerRows[m.harnessPickerIdx].ID; got != tc.want {
				t.Errorf("cursor on %q, want %q", got, tc.want)
			}
			wantLabels := 0
			if tc.last == tc.want {
				wantLabels = 1
			}
			if n := strings.Count(m.View().Content, "(last used)"); n != wantLabels {
				t.Errorf("%d rows labelled last used, want %d", n, wantLabels)
			}
		})
	}
}

// `a`, Enter, Enter repeats the previous choice.
func TestHarnessPickerRunsLastUsed(t *testing.T) {
	m, ran := newPickerModel(t, pickerSnapshot("foo", rowClaude, rowFoo, rowBar))
	press(m, 'a', tea.KeyEnter)
	assertMode(t, m, inputRunTarget)
	if v := m.View().Content; !strings.Contains(v, "run ahjo foo · me/r@one") {
		t.Errorf("run-target title missing:\n%s", v)
	}
	press(m, tea.KeyEnter)
	assertMode(t, m, inputNone)
	if want := [][]string{{"foo", "me/r@one"}}; !slices.EqualFunc(*ran, want, slices.Equal) {
		t.Errorf("ran %v, want %v", *ran, want)
	}
}

// The cursor stops at both ends, and a harness without a login is selectable.
func TestHarnessPickerNavigation(t *testing.T) {
	m, ran := newPickerModel(t, pickerSnapshot("", rowClaude, rowFoo, rowBar))
	press(m, 'a', tea.KeyUp)
	if m.harnessPickerIdx != 0 {
		t.Errorf("up from the first row: idx = %d", m.harnessPickerIdx)
	}
	press(m, tea.KeyDown, tea.KeyDown, tea.KeyDown, tea.KeyEnter, tea.KeyEnter)
	if want := [][]string{{"bar", "me/r@one"}}; !slices.EqualFunc(*ran, want, slices.Equal) {
		t.Errorf("ran %v, want %v", *ran, want)
	}
}

func TestHarnessPickerSkippedForClaudeOnly(t *testing.T) {
	notLoggedIn := rowClaude
	notLoggedIn.LoggedIn = false
	for name, rows := range map[string][]Harness{
		"claude only":      {rowClaude},
		"claude, no login": {notLoggedIn},
		"older in-VM ahjo": nil,
	} {
		t.Run(name, func(t *testing.T) {
			m, ran := newPickerModel(t, pickerSnapshot("foo", rows...))
			press(m, 'a')
			assertMode(t, m, inputRunTarget)
			press(m, tea.KeyEnter)
			if want := [][]string{{"claude", "me/r@one"}}; !slices.EqualFunc(*ran, want, slices.Equal) {
				t.Errorf("ran %v, want %v", *ran, want)
			}
		})
	}
}

func TestHarnessPickerEsc(t *testing.T) {
	m, ran := newPickerModel(t, pickerSnapshot("foo", rowClaude, rowFoo))
	press(m, 'a', tea.KeyEscape)
	assertMode(t, m, inputNone)
	if m.harnessPickerRows != nil || m.harnessPickerAlias != "" {
		t.Error("harness picker state left behind")
	}
	press(m, 'a', tea.KeyEnter, tea.KeyEscape)
	assertMode(t, m, inputNone)
	if m.runTargetSub != "" || m.runTargetAlias != "" {
		t.Error("run-target state left behind")
	}
	if len(*ran) != 0 {
		t.Errorf("ran %v after esc", *ran)
	}
}

// A refresh that reorders branches and drops harnesses, or fails, must change
// neither the target nor the open list.
func TestHarnessPickerSurvivesRefresh(t *testing.T) {
	reordered := pickerSnapshot("bar", rowClaude)
	slices.Reverse(reordered.Branches)
	for name, msg := range map[string]snapshotMsg{
		"reordered": {snap: reordered},
		"failed":    {err: errors.New("vm gone")},
	} {
		t.Run(name, func(t *testing.T) {
			m, ran := newPickerModel(t, pickerSnapshot("foo", rowClaude, rowFoo, rowBar))
			press(m, 'a')
			m.Update(msg)
			if slug := selectedBranchSlug(m.containers); slug == "one" {
				t.Fatal("selection did not move; the test proves nothing")
			}
			assertMode(t, m, inputHarness)
			v := m.View().Content
			for _, want := range []string{"run agent · me/r@one", "  Claude Code", "▸ Foo  (last used)", "  Bar  (not logged in)"} {
				if !strings.Contains(v, want) {
					t.Errorf("view lacks %q:\n%s", want, v)
				}
			}
			press(m, tea.KeyEnter)
			m.Update(msg)
			press(m, tea.KeyEnter)
			if want := [][]string{{"foo", "me/r@one"}}; !slices.EqualFunc(*ran, want, slices.Equal) {
				t.Errorf("ran %v, want %v", *ran, want)
			}
		})
	}
}

func TestHarnessPickerNotLoggedInLabel(t *testing.T) {
	m, _ := newPickerModel(t, pickerSnapshot("bar", rowClaude, rowBar))
	press(m, 'a')
	v := m.View().Content
	if !strings.Contains(v, "▸ Bar  (last used)  (not logged in)") || strings.Count(v, "(not logged in)") != 1 {
		t.Errorf("unexpected labels:\n%s", v)
	}
}

func TestOtherKeysUnchanged(t *testing.T) {
	m, ran := newPickerModel(t, pickerSnapshot("foo", rowClaude, rowFoo))
	press(m, 'h')
	assertMode(t, m, inputRunTarget)
	press(m, tea.KeyEnter)
	if want := [][]string{{"shell", "me/r@one"}}; !slices.EqualFunc(*ran, want, slices.Equal) {
		t.Errorf("ran %v, want %v", *ran, want)
	}

	m.setFocus(focusRepos)
	press(m, 'a')
	assertMode(t, m, inputAddRepo)
	press(m, tea.KeyEscape)

	// The "+ create container" row has no container to run anything in.
	m.setFocus(focusContainers)
	press(m, tea.KeyDown, tea.KeyDown, 'a')
	assertMode(t, m, inputNone)
	if m.flash != "select a container first" {
		t.Errorf("flash = %q", m.flash)
	}
}

func TestSnapshotHarnessJSON(t *testing.T) {
	b, err := json.Marshal(pickerSnapshot("bar", rowClaude, rowBar))
	if err != nil {
		t.Fatal(err)
	}
	var got Snapshot
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Harnesses, []Harness{rowClaude, rowBar}) || got.LastHarness != "bar" {
		t.Errorf("round trip gave %+v, %q", got.Harnesses, got.LastHarness)
	}

	// What an in-VM ahjo without the picker sends.
	old := `{"repos":[{"name":"r","aliases":["me/r"]}],"branches":[],"containers":{},"containers_running":{},"ports_by_branch":{},"mirror_alive":false}`
	got = Snapshot{}
	if err := json.Unmarshal([]byte(old), &got); err != nil {
		t.Fatal(err)
	}
	if got.Harnesses != nil || got.LastHarness != "" {
		t.Errorf("got %+v, %q from a snapshot without the fields", got.Harnesses, got.LastHarness)
	}
}
