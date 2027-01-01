package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/ahjoharnesses"
	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/registry"
)

const fakeCodexAuth = `{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"access_token":"FAKE-ACCESS","refresh_token":""},"last_refresh":"2026-01-01T00:00:00Z"}`

// harnessEnv isolates a test from everything real: a temp HOME, a fake `incus`
// first on PATH that records argv and stdin but never runs the command it is
// given, and seams that fail the test unless it replaces them.
type harnessEnv struct {
	dir      string
	installs []harness.ID
}

func newHarnessEnv(t *testing.T) *harnessEnv {
	t.Helper()
	e := &harnessEnv{dir: t.TempDir()}
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(paths.AhjoDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := `#!/bin/sh
printf '%s\n' "$@" >>"$FAKE_INCUS/argv"
echo x >>"$FAKE_INCUS/calls"
event() { echo "$*" >>"$FAKE_INCUS/events"; }
case "$*" in
*ahjo-check*) event check; cat "$FAKE_INCUS/missing" 2>/dev/null ;;
*ahjo-codex-auth*) event auth; cat >"$FAKE_INCUS/stdin"
   exit "$(cat "$FAKE_INCUS/write-exit" 2>/dev/null || echo 0)" ;;
*ahjo-agy-auth*) event agy-auth; cat >"$FAKE_INCUS/agy-stdin" ;;
*"echo removed"*) event scrub; cat "$FAKE_INCUS/scrub" 2>/dev/null || echo removed ;;
list*) for name; do :; done
   status="$(sed -n "s/^$name //p" "$FAKE_INCUS/containers" 2>/dev/null | tail -n1)"
   [ -n "$status" ] && echo "[{\"name\":\"$name\",\"status\":\"$status\"}]" || echo "[]" ;;
copy*) event "$*"; for name; do :; done; echo "$name Stopped" >>"$FAKE_INCUS/containers" ;;
start*|stop*|delete*) event "$*" ;;
*ahjocontainer.json*) exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(e.dir, "incus"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_INCUS", e.dir)
	t.Setenv("PATH", e.dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	unknownHarnessWarning = sync.Once{}
	oldAuth, oldAgy, oldApply := codexContainerAuth, agyContainerLogin, applyHarness
	t.Cleanup(func() { codexContainerAuth, agyContainerLogin, applyHarness = oldAuth, oldAgy, oldApply })
	agyContainerLogin = func() ([]byte, error) {
		t.Error("unexpected host agy login read")
		return nil, errors.New("unexpected")
	}
	codexContainerAuth = func(context.Context) ([]byte, string, error) {
		t.Error("unexpected host login read")
		return nil, "", errors.New("unexpected")
	}
	applyHarness = func(_ context.Context, _ string, id harness.ID, _ io.Writer) error {
		t.Errorf("unexpected install of %s", id)
		return nil
	}
	return e
}

func (e *harnessEnv) allowInstall(err error) {
	applyHarness = func(_ context.Context, _ string, id harness.ID, _ io.Writer) error {
		e.installs = append(e.installs, id)
		return err
	}
}

func (e *harnessEnv) hostAuth(auth, warning string, err error) {
	codexContainerAuth = func(context.Context) ([]byte, string, error) { return []byte(auth), warning, err }
}

func (e *harnessEnv) put(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *harnessEnv) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(e.dir, name))
	return string(b)
}

func (e *harnessEnv) calls() int { return strings.Count(e.read("calls"), "x") }

func resolved(names ...string) []harness.Harness {
	hs, _ := harness.Resolve(names)
	return hs
}

func TestPrepareHarnesses_ClaudeOnlyMakesNoCalls(t *testing.T) {
	e := newHarnessEnv(t)
	for _, launch := range []harness.ID{"", harness.Claude} {
		if err := prepareHarnesses(context.Background(), "c1", resolved(), launch); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.calls(); n != 0 {
		t.Errorf("%d incus calls, want 0", n)
	}
}

func TestPrepareHarnesses_PresentIsOneCheckPlusAuth(t *testing.T) {
	e := newHarnessEnv(t)
	e.hostAuth(fakeCodexAuth, "", nil)
	if err := prepareHarnesses(context.Background(), "c1", resolved("codex"), harness.Claude); err != nil {
		t.Fatal(err)
	}
	if n := e.calls(); n != 2 {
		t.Errorf("%d incus calls, want 2 (check, auth)", n)
	}
	if got := e.read("stdin"); got != fakeCodexAuth {
		t.Errorf("auth on stdin = %q", got)
	}
	if argv := e.read("argv"); argv == "" || strings.Contains(argv, "FAKE-ACCESS") {
		t.Errorf("login in argv, or argv not recorded: %q", argv)
	}
}

func TestPrepareHarnesses_InstallsMissing(t *testing.T) {
	e := newHarnessEnv(t)
	e.put(t, "missing", "codex\n")
	e.allowInstall(nil)
	e.hostAuth(fakeCodexAuth, "", nil)
	if err := prepareHarnesses(context.Background(), "c1", resolved("codex"), ""); err != nil {
		t.Fatal(err)
	}
	if len(e.installs) != 1 || e.installs[0] != harness.Codex {
		t.Errorf("installs = %v, want [codex]", e.installs)
	}
}

func TestPrepareHarnesses_InstallFailure(t *testing.T) {
	boom := errors.New("download failed")
	for launch, wantErr := range map[harness.ID]bool{"": false, harness.Claude: false, harness.Codex: true} {
		e := newHarnessEnv(t)
		e.put(t, "missing", "codex\n")
		e.allowInstall(boom)
		e.hostAuth(fakeCodexAuth, "", nil)
		err := prepareHarnesses(context.Background(), "c1", resolved("codex"), launch)
		if errors.Is(err, boom) != wantErr || (err != nil) != wantErr {
			t.Errorf("launch %q: err = %v, want failure = %v", launch, err, wantErr)
		}
	}
}

func TestPrepareHarnesses_CancelStopsAttach(t *testing.T) {
	e := newHarnessEnv(t)
	e.put(t, "missing", "codex\n")
	ctx, cancel := context.WithCancel(context.Background())
	applyHarness = func(context.Context, string, harness.ID, io.Writer) error {
		cancel()
		return errors.New("killed")
	}
	if err := prepareHarnesses(ctx, "c1", resolved("codex"), harness.Claude); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want canceled", err)
	}
}

func TestPrepareHarnesses_AuthProblemsDontBlock(t *testing.T) {
	e := newHarnessEnv(t)
	e.hostAuth("", "", errors.New("not logged in"))
	if err := prepareHarnesses(context.Background(), "c1", resolved("codex"), harness.Codex); err != nil {
		t.Errorf("no host login: %v", err)
	}
	e.hostAuth(fakeCodexAuth, "expires soon", nil)
	e.put(t, "write-exit", "10")
	if err := prepareHarnesses(context.Background(), "c1", resolved("codex"), harness.Codex); err != nil {
		t.Errorf("failed write: %v", err)
	}
}

func TestWriteCodexAuth_ErrorsNameTheReasonNotTheLogin(t *testing.T) {
	e := newHarnessEnv(t)
	for code, want := range map[string]string{"10": "symlink", "11": "readable", "12": "jq", "13": "intact", "1": "exit 1"} {
		e.put(t, "write-exit", code)
		err := writeCodexAuth(context.Background(), "c1", []byte(fakeCodexAuth))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "FAKE-ACCESS") {
			t.Errorf("exit %s: err = %v, want mention of %q and no login", code, err, want)
		}
	}
}

// runAuthScript runs the real script against home, which must be a temp dir.
func runAuthScript(t *testing.T, home, input string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	if out, err := exec.Command("mv", "--version").Output(); err != nil || !bytes.Contains(out, []byte("GNU")) {
		t.Skip("needs GNU mv, as in the container")
	}
	mode := "login"
	if input == "config-only" {
		mode, input = input, ""
	}
	cmd := exec.Command("sh", "-c", codexAuthScript, "ahjo-codex-auth", ahjoharnesses.CodexConfigScript, mode)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "FAKE") || strings.Contains(string(out), "OWN") {
		t.Errorf("script printed a login: %q", out)
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out)), cmd.ProcessState.ExitCode()
}

func assertAuthDir(t *testing.T, home, want string) {
	t.Helper()
	dir := filepath.Join(home, ".codex")
	dst := filepath.Join(dir, "auth.json")
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != want {
		t.Errorf("auth.json = %q, %v; want %q", b, err, want)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 || entries[1].Name() != "config.toml" {
		t.Errorf(".codex holds %v, want auth.json and config.toml", entries)
	}
}

func TestCodexAuthScript(t *testing.T) {
	const older = `{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"access_token":"FAKE-OLD","refresh_token":""}}`
	cases := []struct {
		name     string
		existing string // "" = no file
		input    string
		out      string
		code     int
		want     string
	}{
		{"new file", "", fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"replaces ahjo's older copy", older, fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"replaces corrupt file", `{"tokens":`, fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"replaces empty object", `{}`, fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"replaces null", `null`, fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"replaces object without credentials", `{"auth_mode":"chatgpt","OPENAI_API_KEY":null,"tokens":{"access_token":"","refresh_token":null},"last_refresh":"2026-01-01"}`, fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"keeps access token without refresh token", `{"tokens":{"access_token":"OWN"}}`, fakeCodexAuth, "kept", 0, `{"tokens":{"access_token":"OWN"}}`},
		{"keeps empty array", `[]`, fakeCodexAuth, "kept", 0, `[]`},
		{"keeps bare string", `"OWN"`, fakeCodexAuth, "kept", 0, `"OWN"`},
		{"replaces empty file", "EMPTY", fakeCodexAuth, "written", 0, fakeCodexAuth},
		{"keeps API key beside odd tokens", `{"OPENAI_API_KEY":"OWN","tokens":"x"}`, fakeCodexAuth, "kept", 0, `{"OPENAI_API_KEY":"OWN","tokens":"x"}`},
		{"keeps API key beside empty refresh token", `{"OPENAI_API_KEY":"OWN","tokens":{"refresh_token":""}}`, fakeCodexAuth, "kept", 0, `{"OPENAI_API_KEY":"OWN","tokens":{"refresh_token":""}}`},
		{"keeps non-object JSON", `["OWN"]`, fakeCodexAuth, "kept", 0, `["OWN"]`},
		{"keeps own ChatGPT login", `{"tokens":{"access_token":"OWN","refresh_token":"OWN"}}`, fakeCodexAuth, "kept", 0, `{"tokens":{"access_token":"OWN","refresh_token":"OWN"}}`},
		{"keeps own API key", `{"OPENAI_API_KEY":"OWN"}`, fakeCodexAuth, "kept", 0, `{"OPENAI_API_KEY":"OWN"}`},
		{"keeps other credential kinds", `{"auth_mode":"x","tokens":null,"some_token":"OWN"}`, fakeCodexAuth, "kept", 0, `{"auth_mode":"x","tokens":null,"some_token":"OWN"}`},
		{"truncated input keeps old file", older, fakeCodexAuth[:40], "", authTruncated, older},
		{"no input keeps old file", older, "", "", authTruncated, older},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			dst := filepath.Join(home, ".codex", "auth.json")
			if c.existing != "" {
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					t.Fatal(err)
				}
				// Loose mode: a replacement must not inherit it.
				if err := os.WriteFile(dst, []byte(strings.TrimPrefix(c.existing, "EMPTY")), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, code := runAuthScript(t, home, c.input)
			if out != c.out || code != c.code {
				t.Errorf("out = %q, exit %d; want %q, exit %d", out, code, c.out, c.code)
			}
			assertAuthDir(t, home, c.want)
			if c.out == "written" {
				st, err := os.Stat(dst)
				if err != nil || st.Mode().Perm() != 0o600 {
					t.Errorf("mode = %v, %v; want 0600", st.Mode().Perm(), err)
				}
			}
		})
	}
}

func TestCodexAuthScript_RefusesSymlinks(t *testing.T) {
	for _, link := range []string{".codex", ".codex/auth.json"} {
		t.Run(link, func(t *testing.T) {
			home, target := t.TempDir(), t.TempDir()
			dest := target
			if link != ".codex" {
				if err := os.Mkdir(filepath.Join(home, ".codex"), 0o700); err != nil {
					t.Fatal(err)
				}
				dest = filepath.Join(target, "elsewhere.json")
			}
			if err := os.Symlink(dest, filepath.Join(home, link)); err != nil {
				t.Fatal(err)
			}
			if _, code := runAuthScript(t, home, fakeCodexAuth); code != authSymlink {
				t.Errorf("exit %d, want %d", code, authSymlink)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Errorf("wrote through the symlink: %v", entries)
			}
		})
	}
}

func TestMissingHarnessScript(t *testing.T) {
	out, err := exec.Command("bash", "-c", missingHarnessScript, "ahjo-check", "sh", "ahjo-no-such-binary").Output()
	if err != nil || string(out) != "ahjo-no-such-binary\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}
}

func TestLaunchableHarness(t *testing.T) {
	newHarnessEnv(t)
	if h, _, err := launchableHarness(harness.Claude, io.Discard); err != nil || h.LaunchScript() != "exec claude --dangerously-skip-permissions" {
		t.Errorf("claude = %q, %v", h.LaunchScript(), err)
	}
	if _, _, err := launchableHarness(harness.Codex, io.Discard); err == nil || !strings.Contains(err.Error(), "ahjo harness enable codex") {
		t.Errorf("disabled codex: err = %v", err)
	}

	if err := (&config.Config{Harnesses: []string{"codex"}}).Save(); err != nil {
		t.Fatal(err)
	}
	h, enabled, err := launchableHarness(harness.Codex, io.Discard)
	if err != nil || h.LaunchScript() != "exec codex --dangerously-bypass-approvals-and-sandbox" || len(enabled) != 2 {
		t.Errorf("enabled codex = %q, %d enabled, %v", h.LaunchScript(), len(enabled), err)
	}

	if err := os.WriteFile(paths.ConfigPath(), []byte("not toml ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := launchableHarness(harness.Claude, io.Discard); err != nil {
		t.Errorf("claude with a broken config: %v", err)
	}
	if _, _, err := launchableHarness(harness.Codex, io.Discard); err == nil || !strings.Contains(err.Error(), "parse config") {
		t.Errorf("codex with a broken config: err = %v", err)
	}
}

// A disabled harness must fail before any container work.
func TestRunHarness_DisabledTouchesNothing(t *testing.T) {
	e := newHarnessEnv(t)
	if err := runHarness(context.Background(), harness.Codex, "o/r@x", true, true, ""); err == nil {
		t.Fatal("want error")
	}
	if n := e.calls(); n != 0 {
		t.Errorf("%d incus calls, want 0", n)
	}
	if _, err := os.Stat(paths.LastHarnessPath()); !os.IsNotExist(err) {
		t.Errorf("last-harness recorded for a failed launch: %v", err)
	}
}

func TestLoadEnabledHarnesses_WarnsOnce(t *testing.T) {
	newHarnessEnv(t)
	if err := (&config.Config{Harnesses: []string{"codex", "zzz"}}).Save(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for range 2 {
		if hs, err := loadEnabledHarnesses(&buf); err != nil || len(hs) != 2 {
			t.Fatalf("enabled = %v, %v", hs, err)
		}
	}
	if n := strings.Count(buf.String(), "zzz"); n != 1 {
		t.Errorf("warned %d times: %q", n, buf.String())
	}
}

func TestRecordLastHarness(t *testing.T) {
	newHarnessEnv(t)
	recordLastHarness(harness.Claude)
	recordLastHarness(harness.Codex)
	b, err := os.ReadFile(paths.LastHarnessPath())
	if err != nil || string(b) != "codex\n" {
		t.Errorf("last-harness = %q, %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(paths.AhjoDir(), "last-harness-*")); len(left) != 0 {
		t.Errorf("leftovers: %v", left)
	}
}

func TestCodexAuthScript_SeedsConfig(t *testing.T) {
	home := t.TempDir()
	cfg := filepath.Join(home, ".codex", "config.toml")
	if _, code := runAuthScript(t, home, "config-only"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if b, _ := os.ReadFile(cfg); !strings.Contains(string(b), `approval_policy = "never"`) {
		t.Errorf("config.toml = %q", b)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "auth.json")); !os.IsNotExist(err) {
		t.Errorf("config-only touched auth.json: %v", err)
	}
	if err := os.WriteFile(cfg, []byte("# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := runAuthScript(t, home, fakeCodexAuth); out != "written" || code != 0 {
		t.Errorf("out = %q, exit %d", out, code)
	}
	if b, _ := os.ReadFile(cfg); string(b) != "# mine\n" {
		t.Errorf("existing config overwritten: %q", b)
	}
}

// Whatever ahjo writes must be recognised by the removal, and vice versa.
func TestCodexAuthScript_AgreesWithRemoval(t *testing.T) {
	home := t.TempDir()
	runAuthScript(t, home, fakeCodexAuth)
	auth := filepath.Join(home, ".codex", "auth.json")
	out, err := exec.Command("sh", "-c", removeCopiedCodexLoginScript, "sh", auth).Output()
	if err != nil || strings.TrimSpace(string(out)) != "removed" {
		t.Errorf("removal = %q, %v", out, err)
	}
}

func TestEnsureHarnesses_WaitsAndRechecks(t *testing.T) {
	e := newHarnessEnv(t) // any install fails the test
	e.put(t, "missing", "codex\n")
	release, err := lockHarnessInstall(context.Background(), "c1", func() {})
	if err != nil {
		t.Fatal(err)
	}
	// Another container's lock is independent.
	other, err := lockHarnessInstall(context.Background(), "c2", func() { t.Error("waited on another container") })
	if err != nil {
		t.Fatal(err)
	}
	other()

	done := make(chan error, 1)
	go func() { done <- ensureHarnesses(context.Background(), "c1", resolved("codex")[1:], harness.Codex) }()
	select {
	case err := <-done:
		t.Fatalf("did not wait for the lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	e.put(t, "missing", "") // the holder installed it
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := e.calls(); n != 2 {
		t.Errorf("%d checks, want 2", n)
	}
}

func TestLockHarnessInstall_AnnouncesWaitOnceAndHonoursContext(t *testing.T) {
	newHarnessEnv(t)
	release, err := lockHarnessInstall(context.Background(), "c1", func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	waits := 0
	if _, err := lockHarnessInstall(ctx, "c1", func() { waits++ }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want deadline exceeded", err)
	}
	if waits != 1 {
		t.Errorf("announced %d times, want 1", waits)
	}
}

// Only a harness nobody asked to launch gets the shorter limit, and running
// into it doesn't stop the attach.
func TestEnsureHarnesses_SideInstallTimeout(t *testing.T) {
	old := sideInstallTimeout
	sideInstallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sideInstallTimeout = old })
	for launch, limited := range map[harness.ID]bool{harness.Claude: true, harness.Codex: false} {
		e := newHarnessEnv(t)
		e.put(t, "missing", "codex\n")
		applyHarness = func(ctx context.Context, _ string, _ harness.ID, _ io.Writer) error {
			if _, has := ctx.Deadline(); has != limited {
				t.Errorf("launch %s: has deadline = %v, want %v", launch, has, limited)
			}
			if limited {
				<-ctx.Done()
			}
			return ctx.Err()
		}
		if err := ensureHarnesses(context.Background(), "c1", resolved("codex")[1:], launch); err != nil {
			t.Errorf("launch %s: %v", launch, err)
		}
	}
}

const (
	testBase   = "ahjo-o-r"
	testBranch = "ahjo-o-r-feat"
)

// saveTestRepo registers o/r with a default and a feature branch, and tells
// the fake incus which containers exist ("name status" lines).
func saveTestRepo(t *testing.T, e *harnessEnv, containers string) {
	t.Helper()
	reg := &registry.Registry{
		Repos: []registry.Repo{{Name: "o-r", Aliases: []string{"o/r"}, Remote: "https://example.com/o/r", DefaultBase: "main", BaseContainerName: testBase}},
		Branches: []registry.Branch{
			{Repo: "o-r", Aliases: []string{"o/r@main"}, Branch: "main", Slug: "o-r-main", IncusName: testBase, IsDefault: true, SSHPort: 10001},
			{Repo: "o-r", Aliases: []string{"o/r@feat"}, Branch: "feat", Slug: "o-r-feat", IncusName: testBranch, SSHPort: 10002},
		},
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	e.put(t, "containers", containers)
}

func TestInheritHint(t *testing.T) {
	saveTestRepo(t, newHarnessEnv(t), "")
	for container, want := range map[string]string{
		testBranch: "`ahjo shell o/r@main`",
		testBase:   "This is the repo's default branch",
		"unknown":  "`ahjo shell <repo>@<default-branch>`",
	} {
		if got := inheritHint(container); !strings.Contains(got, want) || strings.Contains(got, "ahjo update") {
			t.Errorf("%s: %q, want %q", container, got, want)
		}
	}
}

func TestPrepareBranchContainer_RefusesUpdateOfBase(t *testing.T) {
	for _, force := range []bool{false, true} {
		e := newHarnessEnv(t)
		saveTestRepo(t, e, testBase+" Running\n")
		_, _, err := prepareBranchContainer(context.Background(), "o/r@main", true, force, "", resolved(), harness.Claude)
		if err == nil || !strings.Contains(err.Error(), "--force") || !strings.Contains(err.Error(), "ahjo repo pull o/r") {
			t.Errorf("force %v: err = %v", force, err)
		}
		if n := e.calls(); n != 0 {
			t.Errorf("force %v: %d incus calls, want 0", force, n)
		}
	}
}

func TestPrepareBranchContainer_MissingBase(t *testing.T) {
	cases := []struct {
		name, alias, containers string
		update                  bool
	}{
		{"default branch itself", "o/r@main", "", false},
		{"branch to recreate", "o/r@feat", "", false},
		{"update must not delete the branch", "o/r@feat", testBranch + " Running\n", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newHarnessEnv(t)
			saveTestRepo(t, e, c.containers)
			_, _, err := prepareBranchContainer(context.Background(), c.alias, c.update, true, "", resolved(), harness.Claude)
			if err == nil || !strings.Contains(err.Error(), "no longer exists") {
				t.Errorf("err = %v", err)
			}
			if ev := e.read("events"); ev != "" {
				t.Errorf("containers changed:\n%s", ev)
			}
		})
	}
}

// A recreated branch must lose the inherited login even with only Claude
// enabled, before a fresh one is written, and only once.
func TestPrepareBranchContainer_ScrubsClone(t *testing.T) {
	for _, names := range [][]string{nil, {"codex"}} {
		e := newHarnessEnv(t)
		saveTestRepo(t, e, testBase+" Stopped\n")
		if len(names) > 0 {
			e.hostAuth(fakeCodexAuth, "", nil)
		}
		prepare := func() []string {
			t.Helper()
			e.put(t, "events", "")
			if _, _, err := prepareBranchContainer(context.Background(), "o/r@feat", false, false, "", resolved(names...), harness.Claude); err != nil {
				t.Fatal(err)
			}
			return strings.Split(strings.TrimSpace(e.read("events")), "\n")
		}
		tail := []string{"scrub"}
		if len(names) > 0 {
			tail = append(tail, "check", "auth")
		}
		first := strings.Join(prepare(), ",")
		if want := "start " + testBranch + "," + strings.Join(tail, ","); !strings.Contains(first, "copy ") || !strings.HasSuffix(first, want) {
			t.Errorf("%v: first attach = %s, want a copy, then ...%s", names, first, want)
		}
		if second := strings.Join(prepare(), ","); strings.Contains(second, "scrub") || strings.Contains(second, "copy") {
			t.Errorf("%v: second attach = %s", names, second)
		}
	}
}

func TestScrubClonedLogins_RetriesAfterFailure(t *testing.T) {
	e := newHarnessEnv(t)
	if err := markClonedLogins("c1"); err != nil {
		t.Fatal(err)
	}
	e.put(t, "scrub", "nojq\n")
	scrubClonedLogins(context.Background(), "c1")
	e.put(t, "scrub", "kept\n") // the user's own login: nothing left to do
	scrubClonedLogins(context.Background(), "c1")
	scrubClonedLogins(context.Background(), "c1")
	if n := e.calls(); n != 2 {
		t.Errorf("%d calls, want 2 (failed, settled)", n)
	}
}

func TestEnsureHarnesses_PausesAfterTimeout(t *testing.T) {
	old := sideInstallTimeout
	sideInstallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { sideInstallTimeout = old })
	e := newHarnessEnv(t)
	e.put(t, "missing", "codex\n")
	installs := 0
	applyHarness = func(ctx context.Context, _ string, _ harness.ID, _ io.Writer) error {
		installs++
		if _, limited := ctx.Deadline(); limited {
			<-ctx.Done()
			return errors.New("install.sh timed out")
		}
		return nil
	}
	attach := func(container string, launch harness.ID, want int, why string) {
		t.Helper()
		installs = 0
		if err := ensureHarnesses(context.Background(), container, resolved("codex")[1:], launch); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
		if installs != want {
			t.Errorf("%s: %d installs, want %d", why, installs, want)
		}
	}
	attach("c1", harness.Claude, 1, "first attach")
	attach("c1", harness.Claude, 0, "paused")
	attach("c1", "", 0, "paused for a shell too")
	attach("c2", harness.Claude, 1, "other container")

	yesterday := time.Now().Add(-sideInstallPause - time.Minute)
	if err := os.Chtimes(sideInstallMarker("c1"), yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	attach("c1", harness.Claude, 1, "expired")
	attach("c1", harness.Claude, 0, "paused again")

	attach("c1", harness.Codex, 1, "launching it ignores the pause")
	if sideInstallsPaused("c1") {
		t.Error("launching the harness did not clear the pause")
	}
}

func TestEnsureHarnesses_OtherFailuresDontPause(t *testing.T) {
	e := newHarnessEnv(t)
	e.put(t, "missing", "codex\n")
	e.allowInstall(errors.New("download failed"))
	for range 2 {
		if err := ensureHarnesses(context.Background(), "c1", resolved("codex")[1:], harness.Claude); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.installs) != 2 {
		t.Errorf("%d installs, want 2", len(e.installs))
	}
}

func TestAliasForContainer(t *testing.T) {
	saveTestRepo(t, newHarnessEnv(t), "")
	if got := aliasForContainer(testBranch); got != "o/r@feat" {
		t.Errorf("alias = %q", got)
	}
	if got := aliasForContainer("unknown"); got != "<alias>" {
		t.Errorf("unknown = %q", got)
	}
}
