package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/initflow"
	"github.com/lasselaakkonen/ahjo/internal/paths"
)

// fakeHost is a harnessSetup whose host state lives in memory. calls records
// installs and logins in order.
type fakeHost struct {
	*harnessSetup
	out        *bytes.Buffer
	st         harness.HostStatus
	calls      []string
	installErr error
	loginErr   error
}

func newFakeHost(t *testing.T, tty bool, input string) *fakeHost {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := &fakeHost{out: &bytes.Buffer{}}
	f.harnessSetup = &harnessSetup{
		ctx: context.Background(), in: strings.NewReader(input), out: f.out, isTTY: tty,
		// Most tests are about one optional agent; others widen this.
		supported: resolved("codex"),
		status:    func(harness.ID) harness.HostStatus { return f.st },
		readKey: func(string) (string, error) {
			t.Error("readKey called")
			return "", io.EOF
		},
		install: func(_ io.Writer, id harness.ID) error {
			f.calls = append(f.calls, "install "+string(id))
			if f.installErr == nil {
				f.st.Installed = true
			}
			return f.installErr
		},
		login: func(_ io.Writer, id harness.ID) error {
			f.calls = append(f.calls, "login "+string(id))
			if f.loginErr == nil {
				f.st.LoggedIn = true
			}
			return f.loginErr
		},
		baseImageExists: func() (bool, error) { return false, nil },
		containers:      func() (running, stopped []string, err error) { return nil, nil, nil },
		removeCopiedLogin: func(context.Context, string, harness.ID) (bool, error) {
			t.Error("removeCopiedLogin called")
			return false, nil
		},
	}
	return f
}

// runInit runs init's harness steps as the Mac shim does, with -y.
func (f *fakeHost) runInit(t *testing.T, flag string) {
	t.Helper()
	var selected []harness.ID
	if flag != "" {
		ids, err := config.ParseHarnesses(flag, harnessIDs())
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			selected = append(selected, harness.ID(id))
		}
	}
	r := initflow.Runner{Yes: true, In: strings.NewReader(""), Out: f.out, Err: f.out}
	steps := append([]initflow.Step{f.chooseStep(selected, flag != "")}, f.setupSteps()...)
	if err := r.Execute(steps); err != nil {
		t.Fatalf("init must not fail: %v\n%s", err, f.out)
	}
}

func codexEnabled(t *testing.T) bool {
	t.Helper()
	enabled, _, err := loadHarnesses()
	if err != nil {
		t.Fatal(err)
	}
	return hasHarness(enabled, harness.Codex)
}

func TestInitHarnesses(t *testing.T) {
	installed := harness.HostStatus{Installed: true}
	ready := harness.HostStatus{Installed: true, LoggedIn: true}
	both := []string{"install codex", "login codex"}
	cases := []struct {
		name    string
		tty     bool
		input   string
		flag    string
		enabled bool // before init
		st      harness.HostStatus
		want    bool // enabled afterwards
		calls   []string
		output  string
	}{
		{name: "not installed, yes", tty: true, input: "y\n", want: true, calls: both, output: "Install Codex? [y/N]"},
		{name: "not installed, enter means no", tty: true, input: "\n", output: "skipped"},
		{name: "installed, enter means yes", tty: true, input: "\n", st: installed, want: true, calls: []string{"login codex"}, output: "Use Codex in ahjo containers? [Y/n]"},
		{name: "installed, no", tty: true, input: "n\n", st: ready, output: "skipped"},
		{name: "installed, end of input is not consent", tty: true, st: ready, output: "skipped"},
		{name: "logged in already", tty: true, input: "\n", st: ready, want: true, output: "[ok]   Set up Codex"},
		{name: "already enabled asks nothing", tty: true, enabled: true, st: ready, want: true, output: "enabled: Claude Code, Codex"},
		{name: "already enabled, login missing", tty: true, enabled: true, st: installed, want: true, calls: []string{"login codex"}},
		{name: "no terminal enables nothing", input: "y\n", st: ready, output: "no terminal"},
		{name: "no terminal, enabled: no login attempt", enabled: true, st: installed, want: true, output: "ahjo harness login codex"},
		{name: "flag codex, no terminal", flag: "codex", want: true, calls: []string{"install codex"}, output: "ahjo harness login codex"},
		{name: "flag codex, terminal", tty: true, flag: "codex", want: true, calls: both},
		{name: "flag none", tty: true, input: "y\n", flag: "none", st: ready},
		{name: "flag none doesn't disable", tty: true, flag: "none", enabled: true, st: ready, want: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHost(t, c.tty, c.input)
			f.st = c.st
			if c.enabled {
				if err := saveHarness(harness.Codex, true); err != nil {
					t.Fatal(err)
				}
			}
			f.runInit(t, c.flag)
			if got := codexEnabled(t); got != c.want {
				t.Errorf("enabled = %v, want %v", got, c.want)
			}
			if !slices.Equal(f.calls, c.calls) {
				t.Errorf("calls = %q, want %q", f.calls, c.calls)
			}
			if !strings.Contains(f.out.String(), c.output) {
				t.Errorf("output lacks %q:\n%s", c.output, f.out)
			}
			asked := strings.Contains(f.out.String(), "Codex? [") || strings.Contains(f.out.String(), "containers? [")
			if wantAsk := c.tty && c.flag == "" && !c.enabled; asked != wantAsk {
				t.Errorf("asked = %v, want %v:\n%s", asked, wantAsk, f.out)
			}
		})
	}
}

func TestInitContinuesWhenHarnessSetupFails(t *testing.T) {
	for _, failing := range []string{"install", "login"} {
		t.Run(failing, func(t *testing.T) {
			f := newFakeHost(t, true, "y\n")
			if failing == "install" {
				f.installErr = errors.New("boom")
			} else {
				f.loginErr = errors.New("boom")
			}
			f.runInit(t, "")
			if !codexEnabled(t) {
				t.Error("the choice should survive a failed setup")
			}
			for _, want := range []string{"boom", "ahjo harness login codex"} {
				if !strings.Contains(f.out.String(), want) {
					t.Errorf("output lacks %q:\n%s", want, f.out)
				}
			}
		})
	}
}

func TestInitNotesExistingImage(t *testing.T) {
	for _, exists := range []bool{true, false} {
		f := newFakeHost(t, true, "y\n")
		f.baseImageExists = func() (bool, error) { return exists, nil }
		f.runInit(t, "")
		if got := strings.Contains(f.out.String(), "each existing container installs Codex"); got != exists {
			t.Errorf("image exists = %v, note shown = %v", exists, got)
		}
	}
}

// Answers typed ahead for a later question, or for the login itself, must
// still be there when it reads.
func TestConfirmLeavesLaterInputUnread(t *testing.T) {
	f := newFakeHost(t, true, "y\nn\nrest")
	for _, want := range []bool{true, false} {
		if got, err := f.confirm("?", false); err != nil || got != want {
			t.Fatalf("got %v, %v; want %v", got, err, want)
		}
	}
	if rest, _ := io.ReadAll(f.in); string(rest) != "rest" {
		t.Fatalf("left %q, want %q", rest, "rest")
	}
}

func TestConfirmStopsOnCtrlC(t *testing.T) {
	f := newFakeHost(t, true, "")
	r, w := io.Pipe() // never answers
	t.Cleanup(func() { _ = w.Close() })
	f.in = r
	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, err := f.confirm("?", true); !errors.Is(err, initflow.ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
}

func TestReExecKeepsInitFlags(t *testing.T) {
	for want, o := range map[string]vmInitOptions{
		"init":                            {},
		"init -y":                         {yes: true},
		"init -y --harnesses 'none'":      {yes: true, hasHarnesses: true},
		"init --harnesses 'claude,codex'": {hasHarnesses: true, harnesses: []string{"claude", "codex"}},
	} {
		if got := o.reExecArgs(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestInitRejectsUnknownHarness(t *testing.T) {
	if !insideLinuxVM() {
		t.Skip("in-VM init only")
	}
	t.Setenv("HOME", t.TempDir())
	cmd := newInitCmd()
	cmd.SetArgs([]string{"--harnesses", "bogus"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	// Validation comes before the first step, so nothing is executed.
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestChooseStepComesBeforeImageBuild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var titles []string
	for _, s := range vmInitSteps(context.Background(), vmInitOptions{yes: true}) {
		titles = append(titles, s.Title)
	}
	choose := stepIndex(titles, "Choose coding agents")
	build := slices.IndexFunc(titles, func(s string) bool { return strings.HasPrefix(s, "Build ahjo-base") })
	if choose < 0 || build < 0 || choose > build {
		t.Fatalf("choose at %d, build at %d", choose, build)
	}
}

func TestEnableCommand(t *testing.T) {
	codex, _ := harness.Get(harness.Codex)
	claude, _ := harness.Get(harness.Claude)

	f := newFakeHost(t, true, "")
	if err := f.enableCommand(claude); err != nil || len(f.calls) != 0 {
		t.Fatalf("claude: %v, calls %q", err, f.calls)
	}
	if err := f.enableCommand(codex); err != nil {
		t.Fatal(err)
	}
	if want := []string{"install codex", "login codex"}; !slices.Equal(f.calls, want) || !codexEnabled(t) {
		t.Fatalf("calls %q, enabled %v", f.calls, codexEnabled(t))
	}

	f = newFakeHost(t, true, "")
	f.loginErr = errors.New("boom")
	if err := f.enableCommand(codex); err == nil || !strings.Contains(err.Error(), "ahjo harness login codex") {
		t.Fatalf("err = %v, want one naming the retry command", err)
	}
	if !codexEnabled(t) {
		t.Error("should stay enabled after a failed login")
	}
}

func TestLoginCommand(t *testing.T) {
	codex, _ := harness.Get(harness.Codex)
	f := newFakeHost(t, true, "")
	f.st = harness.HostStatus{Installed: true, LoggedIn: true}
	if err := f.loginCommand(codex); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"login codex"}) {
		t.Errorf("calls = %q, want a login over the existing one", f.calls)
	}
	if !strings.Contains(f.out.String(), "ahjo harness enable codex") {
		t.Errorf("no hint that it isn't enabled:\n%s", f.out)
	}

	f = newFakeHost(t, false, "")
	if err := f.loginCommand(codex); err == nil || len(f.calls) != 0 {
		t.Errorf("without a terminal: err %v, calls %q", err, f.calls)
	}
}

func TestDisableCommand(t *testing.T) {
	codex, _ := harness.Get(harness.Codex)
	claude, _ := harness.Get(harness.Claude)

	f := newFakeHost(t, true, "")
	if err := f.disableCommand(claude); err == nil {
		t.Fatal("claude was disabled")
	}

	for _, c := range []struct {
		name    string
		tty     bool
		input   string
		removed bool
	}{
		{"yes", true, "y\n", true},
		{"enter means no", true, "\n", false},
		{"no terminal", false, "y\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHost(t, c.tty, c.input)
			if err := saveHarness(harness.Codex, true); err != nil {
				t.Fatal(err)
			}
			f.containers = func() (running, stopped []string, err error) {
				return []string{"ahjo-a", "ahjo-b"}, []string{"ahjo-off"}, nil
			}
			var got []string
			f.removeCopiedLogin = func(_ context.Context, name string, id harness.ID) (bool, error) {
				if id != harness.Codex {
					t.Errorf("removing the login of %s", id)
				}
				got = append(got, name)
				return true, nil
			}
			if err := f.disableCommand(codex); err != nil {
				t.Fatal(err)
			}
			if codexEnabled(t) {
				t.Error("still enabled")
			}
			for _, want := range []string{"Existing containers keep", "not checked for a copied login: ahjo-off", "within 10 days"} {
				if !strings.Contains(f.out.String(), want) {
					t.Errorf("output lacks %q:\n%s", want, f.out)
				}
			}
			var want []string
			if c.removed {
				want = []string{"ahjo-a", "ahjo-b"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("removed from %q, want %q", got, want)
			}
		})
	}
}

// Runs the real in-container script on fake files: only ahjo's own copy may
// ever be deleted.
func TestRemoveCopiedCodexLoginScript(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	run := func(t *testing.T, path string) string {
		t.Helper()
		out, err := exec.Command("sh", "-c", removeCopiedCodexLoginScript, "sh", path).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const copied = `{"OPENAI_API_KEY":null,"tokens":{"access_token":"fake","refresh_token":""}}`
	for _, c := range []struct{ name, body, want string }{
		{"ahjo's copy", copied, "removed"},
		{"own login", `{"tokens":{"access_token":"fake","refresh_token":"fake-r"}}`, "kept"},
		{"null refresh token", `{"tokens":{"access_token":"fake","refresh_token":null}}`, "kept"},
		{"missing refresh token", `{"tokens":{"access_token":"fake"}}`, "kept"},
		{"API key login", `{"OPENAI_API_KEY":"fake-k","tokens":null}`, "kept"},
		{"API key beside empty token", `{"OPENAI_API_KEY":"fake-k","tokens":{"refresh_token":""}}`, "kept"},
		{"not JSON", `fake-secret {`, "kept"},
		{"empty file", ``, "kept"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "auth.json")
			if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := run(t, path); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if _, err := os.Stat(path); os.IsNotExist(err) != (c.want == "removed") {
				t.Errorf("file state after %q: %v", c.want, err)
			}
		})
	}
	t.Run("absent", func(t *testing.T) {
		if got := run(t, filepath.Join(t.TempDir(), "auth.json")); got != "absent" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "real.json")
		if err := os.WriteFile(target, []byte(copied), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "auth.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if got := run(t, link); got != "kept" {
			t.Errorf("got %q", got)
		}
	})
}

func TestListHarnesses(t *testing.T) {
	f := newFakeHost(t, false, "")
	f.st = harness.HostStatus{Installed: true, LoggedIn: true, ExpiresAt: time.Now().Add(time.Hour)}
	if err := config.SetHarness("newer-agent", true); err != nil {
		t.Fatal(err)
	}
	if err := f.list(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"claude", "codex", "token valid until", `"newer-agent"`} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, f.out)
		}
	}
}

func TestUpdateHarnessStep(t *testing.T) {
	f := newFakeHost(t, false, "")
	r := initflow.Runner{Yes: true, In: strings.NewReader(""), Out: f.out}
	run := func() error { return r.Execute([]initflow.Step{f.updateStep()}) }

	if err := run(); err != nil || len(f.calls) != 0 {
		t.Fatalf("Claude only: err %v, calls %q", err, f.calls)
	}
	if err := saveHarness(harness.Codex, true); err != nil {
		t.Fatal(err)
	}
	f.installErr = errors.New("boom")
	if err := run(); err != nil {
		t.Fatalf("a failed refresh must only warn: %v", err)
	}
	if !slices.Equal(f.calls, []string{"install codex"}) || !strings.Contains(f.out.String(), "warn: could not refresh Codex: boom") {
		t.Fatalf("calls %q, output:\n%s", f.calls, f.out)
	}
}

// The lock guards the config write only. Holding it during an install or login
// would block every other ahjo command.
func TestHarnessSetupRunsUnlocked(t *testing.T) {
	f := newFakeHost(t, true, "y\n")
	check := func(what string) {
		// flock(1) contends with ahjo's own lock on the same file.
		if out, err := exec.Command("flock", "-n", paths.LockPath(), "true").CombinedOutput(); err != nil {
			t.Errorf("lock held during %s: %v %s", what, err, out)
		}
	}
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not installed")
	}
	install, login := f.install, f.login
	f.install = func(w io.Writer, id harness.ID) error { check("install"); return install(w, id) }
	f.login = func(w io.Writer, id harness.ID) error { check("login"); return login(w, id) }
	f.runInit(t, "")
	if len(f.calls) != 2 {
		t.Fatalf("calls = %q", f.calls)
	}
}

// An API-key login, say, may only be overwritten after an explicit yes.
func TestReplacingExistingLogin(t *testing.T) {
	codex, _ := harness.Get(harness.Codex)
	apiKey := harness.HostStatus{Installed: true, ReplacesLogin: true, Detail: "an API-key login"}
	for _, c := range []struct {
		name  string
		tty   bool
		input string
		run   func(*testing.T, *fakeHost)
		calls []string
	}{
		{"init, use and replace", true, "y\ny\n", func(t *testing.T, f *fakeHost) { f.runInit(t, "") }, []string{"login codex"}},
		{"init, enter doesn't enable", true, "\ny\n", func(t *testing.T, f *fakeHost) { f.runInit(t, "") }, nil},
		{"init, enter doesn't replace", true, "y\n\n", func(t *testing.T, f *fakeHost) { f.runInit(t, "") }, nil},
		{"init, flag is not consent to replace", true, "\n", func(t *testing.T, f *fakeHost) { f.runInit(t, "codex") }, nil},
		{"init, no terminal", false, "y\n", func(t *testing.T, f *fakeHost) { f.runInit(t, "codex") }, nil},
		{"enable, no", true, "n\n", func(t *testing.T, f *fakeHost) {
			if err := f.enableCommand(codex); err != nil {
				t.Error(err)
			}
		}, nil},
		{"login, no", true, "n\n", func(t *testing.T, f *fakeHost) {
			if err := f.loginCommand(codex); err != nil {
				t.Error(err)
			}
			if strings.Contains(f.out.String(), "Logged in to") {
				t.Errorf("claims a login that was declined:\n%s", f.out)
			}
		}, nil},
		{"login, yes", true, "y\n", func(t *testing.T, f *fakeHost) {
			if err := f.loginCommand(codex); err != nil {
				t.Error(err)
			}
		}, []string{"login codex"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHost(t, c.tty, c.input)
			f.st = apiKey
			c.run(t, f)
			if !slices.Equal(f.calls, c.calls) {
				t.Errorf("calls = %q, want %q\n%s", f.calls, c.calls, f.out)
			}
			if !strings.Contains(f.out.String(), apiKey.Detail) {
				t.Errorf("output doesn't say what the existing login is:\n%s", f.out)
			}
		})
	}
}

// A usable login with an API key beside it: only logging in again touches the
// key, so only that asks, and nothing claims the login can't be passed on.
func TestReplacingAPIKeyBesideLogin(t *testing.T) {
	codex, _ := harness.Get(harness.Codex)
	for _, c := range []struct {
		name, input string
		init        bool
		asks        bool
		calls       []string
	}{
		{"init reuses the login", "y\n", true, false, nil},
		{"login, enter keeps the key", "\n", false, true, nil},
		{"login, yes", "y\n", false, true, []string{"login codex"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHost(t, true, c.input)
			f.st = harness.HostStatus{Installed: true, LoggedIn: true, ReplacesAPIKey: true}
			if c.init {
				f.runInit(t, "")
			} else if err := f.loginCommand(codex); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.calls, c.calls) {
				t.Errorf("calls = %q, want %q", f.calls, c.calls)
			}
			out := f.out.String()
			if strings.Contains(out, "API key") != c.asks || strings.Contains(out, "can't pass") {
				t.Errorf("output:\n%s", out)
			}
			if done := strings.Contains(out, "Logged in to"); done != (c.calls != nil) {
				t.Errorf("claims a login = %v:\n%s", done, out)
			}
		})
	}
}

// The list prints Detail in its own column; describeHost must not repeat it.
func TestDescribeHost(t *testing.T) {
	for want, st := range map[string]harness.HostStatus{
		"not installed":                         {Detail: "not installed"},
		"installed, logged in":                  {Installed: true, LoggedIn: true},
		"installed, not logged in (an API key)": {Installed: true, Detail: "an API key"},
	} {
		if got := describeHost(st); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// On a Mac "this host" reads as the Mac, where the agents may well be installed.
func TestInitNamesTheVM(t *testing.T) {
	for _, inVM := range []bool{true, false} {
		f := newFakeHost(t, true, "n\n")
		f.inVM = inVM
		f.runInit(t, "")
		out := f.out.String()
		if got := strings.Contains(out, "not your Mac") && strings.Contains(out, "Found in the VM:"); got != inVM {
			t.Errorf("inVM=%v: VM named = %v in:\n%s", inVM, got, out)
		}
		if got := strings.Contains(out, "Found on this host:"); got == inVM {
			t.Errorf("inVM=%v: wrong heading in:\n%s", inVM, out)
		}
	}
}
