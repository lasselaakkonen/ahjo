package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
	"github.com/lasselaakkonen/ahjo/internal/tui/top"
)

func TestLoadSnapshotHarnesses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv(tokenstore.TokenEnv, "")
	load := func() top.Snapshot {
		t.Helper()
		snap, err := loadSnapshotInVM()
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}

	snap := load()
	claude := top.Harness{ID: harness.Claude, Name: "Claude Code"}
	if !slices.Equal(snap.Harnesses, []top.Harness{claude}) || snap.LastHarness != "" {
		t.Errorf("fresh home: %+v, last %q", snap.Harnesses, snap.LastHarness)
	}

	if err := (&config.Config{Harnesses: []string{"codex"}}).Save(); err != nil {
		t.Fatal(err)
	}
	if err := tokenstore.SetToken("fake"); err != nil {
		t.Fatal(err)
	}
	recordLastHarness(harness.Codex)
	snap = load()
	claude.LoggedIn = true
	want := []top.Harness{claude, {ID: harness.Codex, Name: "Codex"}}
	if !slices.Equal(snap.Harnesses, want) || snap.LastHarness != harness.Codex {
		t.Errorf("codex enabled: %+v, last %q", snap.Harnesses, snap.LastHarness)
	}

	// A broken config must not take the whole TUI down.
	if err := os.WriteFile(paths.ConfigPath(), []byte("not toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	if snap = load(); !slices.Equal(snap.Harnesses, []top.Harness{claude}) {
		t.Errorf("broken config: %+v", snap.Harnesses)
	}
}
