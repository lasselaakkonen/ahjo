package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/initflow"
	"github.com/lasselaakkonen/ahjo/internal/ttysecret"
)

// captureOutput returns what f writes to stdout and stderr.
func captureOutput(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = file, file
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()
	f()
	b, _ := os.ReadFile(file.Name())
	return string(b)
}

func TestEnsureHarnesses_InstallsOnlyTheLaunched(t *testing.T) {
	for _, paused := range []bool{false, true} {
		e := newHarnessEnv(t)
		e.put(t, "missing", "codex\nagy\nopencode\n")
		e.allowInstall(nil)
		if err := os.MkdirAll(harnessInstallDir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if paused {
			pauseSideInstalls("c1")
		}
		out := captureOutput(t, func() {
			if err := ensureHarnesses(context.Background(), "c1", resolved("codex", "agy", "opencode")[1:], harness.Agy); err != nil {
				t.Error(err)
			}
		})
		if !slices.Equal(e.installs, []harness.ID{harness.Agy}) || sideInstallsPaused("c1") != paused {
			t.Errorf("paused %v: installs %v, paused afterwards %v", paused, e.installs, sideInstallsPaused("c1"))
		}
		if later := strings.Contains(out, "a later attach installs"); later == paused {
			t.Errorf("paused %v: output:\n%s", paused, out)
		}
		if paused && !strings.Contains(out, "`ahjo codex <alias>`, `ahjo opencode <alias>`") {
			t.Errorf("output lacks a command per agent:\n%s", out)
		}
	}
}

func TestEnsureHarnesses_SideInstallsShareOneBudget(t *testing.T) {
	old := sideInstallTimeout
	sideInstallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sideInstallTimeout = old })
	e := newHarnessEnv(t)
	e.put(t, "missing", "codex\nagy\nopencode\n")
	var deadlines []time.Time
	applyHarness = func(ctx context.Context, _ string, id harness.ID, _ io.Writer) error {
		d, _ := ctx.Deadline()
		deadlines = append(deadlines, d)
		if id == harness.Codex {
			time.Sleep(20 * time.Millisecond)
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	out := captureOutput(t, func() {
		if err := ensureHarnesses(context.Background(), "c1", resolved("codex", "agy", "opencode")[1:], harness.Claude); err != nil {
			t.Error(err)
		}
	})
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || !sideInstallsPaused("c1") {
		t.Errorf("deadlines %v, paused %v; want the same one twice, then a pause", deadlines, sideInstallsPaused("c1"))
	}
	if !strings.Contains(out, "Antigravity, OpenCode not installed") || !strings.Contains(out, "`ahjo agy <alias>`, `ahjo opencode <alias>`") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInitStopsOnCtrlC(t *testing.T) {
	run := func(f *fakeHost, id harness.ID) error {
		if err := saveHarness(id, true); err != nil {
			t.Fatal(err)
		}
		r := initflow.Runner{Yes: true, In: strings.NewReader(""), Out: f.out}
		return r.Execute(f.setupSteps())
	}
	t.Run("during a login", func(t *testing.T) {
		f := newFakeHost(t, true, "")
		ctx, cancel := context.WithCancel(context.Background())
		f.ctx = ctx
		f.login = func(io.Writer, harness.ID) error { cancel(); return errors.New("signal: interrupt") }
		if err := run(f, harness.Codex); !errors.Is(err, initflow.ErrAborted) || strings.Contains(f.out.String(), "continuing") {
			t.Errorf("err = %v, output:\n%s", err, f.out)
		}
	})
	t.Run("at a masked prompt", func(t *testing.T) {
		f, _ := opencodeHost(t, " \r")
		f.readKey = func(string) (string, error) { return "", fmt.Errorf("read password: %w", ttysecret.ErrInterrupted) }
		if err := run(f, harness.Opencode); !errors.Is(err, initflow.ErrAborted) || strings.Contains(f.out.String(), "continuing") {
			t.Errorf("err = %v, output:\n%s", err, f.out)
		}
	})
}

func TestInitShowsAgyHintWhenSkipping(t *testing.T) {
	f := newFakeHost(t, true, "")
	f.supported = resolved("agy")
	f.st = harness.HostStatus{Installed: true, LoggedIn: true}
	f.runInit(t, "agy")
	if out := f.out.String(); !strings.Contains(out, "[ok]   Set up Antigravity") || !strings.Contains(out, "Run `agy` here once") {
		t.Errorf("output:\n%s", out)
	}
}
