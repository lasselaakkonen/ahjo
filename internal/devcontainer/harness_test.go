package devcontainer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/config"
)

// fakeIncus puts a recording `incus` first on PATH. It never runs the command
// it is given, and fails install.sh runs when failInstall is set. Returns a
// reader for the recorded calls.
func fakeIncus(t *testing.T, failInstall bool) func() string {
	t.Helper()
	dir := t.TempDir()
	exit := "0"
	if failInstall {
		exit = "1"
	}
	script := "#!/bin/sh\necho \"$*\" >>'" + dir + "/log'\ncase \"$*\" in *install.sh) exit " + exit + ";; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "incus"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "log"))
		return string(b)
	}
}

func enableHarnesses(t *testing.T, names ...string) {
	t.Helper()
	if err := (&config.Config{Harnesses: names}).Save(); err != nil {
		t.Fatal(err)
	}
}

func TestBakeHarnesses_ClaudeOnlyMakesNoCalls(t *testing.T) {
	log := fakeIncus(t, false)
	if err := bakeHarnesses(context.Background(), "b1", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := log(); got != "" {
		t.Errorf("incus calls: %s", got)
	}
}

func TestBakeHarnesses_InstallsEnabled(t *testing.T) {
	log := fakeIncus(t, false)
	enableHarnesses(t, "claude", "codex", "zzz")
	var out bytes.Buffer
	if err := bakeHarnesses(context.Background(), "b1", &out); err != nil {
		t.Fatal(err)
	}
	if got := log(); !strings.Contains(got, "--env HARNESSES=codex ") || strings.Contains(got, "HARNESSES=claude") {
		t.Errorf("incus calls:\n%s", got)
	}
	if !strings.Contains(out.String(), `"zzz"`) {
		t.Errorf("no warning about the unknown name: %s", out.String())
	}
}

// The old image is already gone by now, so a failed install must not stop the
// new one from being published.
func TestBakeHarnesses_InstallFailureOnlyWarns(t *testing.T) {
	fakeIncus(t, true)
	enableHarnesses(t, "codex")
	var out bytes.Buffer
	if err := bakeHarnesses(context.Background(), "b1", &out); err != nil {
		t.Fatalf("err = %v, want a warning only", err)
	}
	if !strings.Contains(out.String(), "could not install Codex") || !strings.Contains(out.String(), "repos added from this image") {
		t.Errorf("out = %s", out.String())
	}
}

func TestBakeHarnesses_CancelIsReturned(t *testing.T) {
	fakeIncus(t, false)
	enableHarnesses(t, "codex")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := bakeHarnesses(ctx, "b1", &bytes.Buffer{}); err == nil {
		t.Error("canceled build reported success")
	}
}
