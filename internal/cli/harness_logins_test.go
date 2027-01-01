package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/ahjoharnesses"
	"github.com/lasselaakkonen/ahjo/internal/harness"
)

const (
	agyP = "antigravity-oauth-token"
	agyU = agyP + "-unified"
	agyS = agyU + "-session"

	onboardingDone = `{"consumerOnboardingComplete":true,"enterpriseOnboardingComplete":false,"onboardingComplete":true}`
)

func agyJSON(refresh, access string) string {
	return `{"token":{"access_token":"FAKE-` + access + `","token_type":"Bearer","refresh_token":"FAKE-` + refresh + `","expiry":"2026-01-01T00:00:00Z"},"auth_method":"consumer","unified":true}`
}

// agyBox is a container home that the real scripts run against.
type agyBox struct {
	t    *testing.T
	home string
}

func newAgyBox(t *testing.T) agyBox {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	if out, err := exec.Command("mv", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU") {
		t.Skip("needs GNU coreutils, as in the container")
	}
	return agyBox{t, t.TempDir()}
}

func (b agyBox) path(name string) string {
	return filepath.Join(b.home, ".gemini", "antigravity-cli", name)
}

func (b agyBox) put(name, body string) {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Dir(b.path(name)), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(b.path(name), []byte(body), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func (b agyBox) run(want string, code int, argv ...string) {
	b.t.Helper()
	input := argv[0]
	cmd := exec.Command("sh", argv[1:]...)
	cmd.Env = []string{"HOME=" + b.home, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		b.t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != want || cmd.ProcessState.ExitCode() != code {
		b.t.Errorf("out = %q, exit %d; want %q, exit %d", out, cmd.ProcessState.ExitCode(), want, code)
	}
}

func (b agyBox) sync(login, onboarding, want string, code int) {
	b.t.Helper()
	mode := "login"
	if login == "" {
		mode = "config-only"
	}
	b.run(want, code, login, "-c", agyAuthScript, "ahjo-agy-auth", ahjoharnesses.AgyConfigScript, mode, onboarding)
}

func (b agyBox) remove(want string) {
	b.t.Helper()
	b.run(want, 0, "", "-c", removeCopiedAgyLoginScript, "sh", b.path(""))
}

// assertLogin checks the three login files; "" means absent.
func (b agyBox) assertLogin(plain, unified, session string) {
	b.t.Helper()
	for name, want := range map[string]string{agyP: plain, agyU: unified, agyS: session} {
		got, err := os.ReadFile(b.path(name))
		if string(got) != want || (want == "") != os.IsNotExist(err) {
			b.t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if left, _ := filepath.Glob(b.path(".antigravity*")); len(left) != 0 {
		b.t.Errorf("temp files left: %v", left)
	}
}

// What agy does to a copy must not make ahjo take it for the user's login.
func TestAgyLoginLifecycle(t *testing.T) {
	a, b := agyJSON("A", "a"), agyJSON("B", "b")
	refreshedA, own := agyJSON("A", "a2"), agyJSON("OWN", "x")

	box := newAgyBox(t)
	box.sync(a, "", "written", 0)
	box.assertLogin(a, "", "")
	if st, err := os.Stat(box.path(agyP)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode: %v, %v", st, err)
	}
	if m, _ := os.ReadFile(box.path(".ahjo-copied-logins")); len(m) != 65 || strings.Contains(string(m), "FAKE") {
		t.Errorf("marker = %q, want one hash", m)
	}

	// Refreshed without D-Bus: a matching pair, left alone.
	box.put(agyU, refreshedA)
	box.put(agyS, "sess")
	box.sync(a, "", "current", 0)
	box.assertLogin(a, refreshedA, "sess")

	// Refreshed with D-Bus later: the session no longer belongs to it.
	hourAgo := time.Now().Add(-time.Hour)
	if err := os.Chtimes(box.path(agyS), hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	box.sync(a, "", "written", 0)
	box.assertLogin(a, "", "")

	// The host switched accounts: nothing of the old one may remain.
	box.put(agyU, refreshedA)
	box.put(agyS, "sess")
	box.sync(b, "", "written", 0)
	box.assertLogin(b, "", "")

	// An agy still running with the old copy writes it back.
	box.put(agyU, refreshedA)
	box.put(agyS, "sess")
	box.sync(b, "", "written", 0)
	box.assertLogin(b, "", "")

	// The user logs in here: theirs stays, ahjo's copy goes.
	box.put(agyU, own)
	box.put(agyS, "own-sess")
	box.sync(b, "", "kept", 0)
	box.assertLogin("", own, "own-sess")
	box.remove("kept")
	box.assertLogin("", own, "own-sess")
}

func TestAgyLoginOwnership(t *testing.T) {
	a, own := agyJSON("A", "a"), agyJSON("OWN", "x")
	for _, c := range []struct {
		name, plain, unified, session string // before
		out                           string
		wantP, wantU, wantS           string
	}{
		{"own login without D-Bus", "", own, "s", "kept", "", own, "s"},
		{"own login with D-Bus", own, "", "", "kept", own, "", ""},
		{"unfamiliar JSON is the user's", `{"token":{"api_key":"OWN"}}`, "", "", "kept", `{"token":{"api_key":"OWN"}}`, "", ""},
		{"corrupt file", `{"token":`, "", "", "written", a, "", ""},
		{"file without a login", `{"token":{"refresh_token":""},"auth_method":"consumer"}`, "", "", "written", a, "", ""},
		{"stray session", "", "", "s", "written", a, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newAgyBox(t)
			for name, body := range map[string]string{agyP: c.plain, agyU: c.unified, agyS: c.session} {
				if body != "" {
					b.put(name, body)
				}
			}
			b.sync(a, "", c.out, 0)
			b.assertLogin(c.wantP, c.wantU, c.wantS)
		})
	}

	t.Run("own login beside a refreshed copy", func(t *testing.T) {
		b := newAgyBox(t)
		b.sync(a, "", "written", 0)
		b.put(agyP, own)
		b.put(agyU, a)
		b.put(agyS, "s")
		b.sync(a, "", "kept", 0)
		b.assertLogin(own, "", "")
	})
	t.Run("truncated input keeps the old copy", func(t *testing.T) {
		b := newAgyBox(t)
		b.sync(a, "", "written", 0)
		b.sync(agyJSON("B", "b")[:60], "", "", authTruncated)
		b.assertLogin(a, "", "")
	})
}

func TestRemoveCopiedAgyLogin(t *testing.T) {
	a := agyJSON("A", "a")
	b := newAgyBox(t)
	b.remove("absent")
	b.put(agyP, a) // the same login, but not put there by ahjo
	b.remove("kept")
	b.assertLogin(a, "", "")

	b = newAgyBox(t)
	b.sync(a, "", "written", 0)
	b.put(agyU, agyJSON("A", "a2"))
	b.put(agyS, "s")
	b.remove("removed")
	b.assertLogin("", "", "")
	b.put(agyU, agyJSON("A", "a3")) // a running agy writes it back
	b.remove("removed")
	b.remove("absent")
}

func TestAgyLoginRefusesSymlinks(t *testing.T) {
	for _, link := range []string{".gemini", ".gemini/antigravity-cli", ".gemini/antigravity-cli/" + agyP} {
		t.Run(link, func(t *testing.T) {
			b := newAgyBox(t)
			target := t.TempDir()
			p := filepath.Join(b.home, link)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			b.sync(agyJSON("A", "a"), onboardingDone, "", authSymlink)
			if left, _ := os.ReadDir(target); len(left) != 0 {
				t.Errorf("wrote through the symlink: %v", left)
			}
		})
	}
}

func TestAgyOnboardingInContainer(t *testing.T) {
	const file = "cache/onboarding.json"
	const incomplete = `{"consumerOnboardingComplete":false,"enterpriseOnboardingComplete":false,"onboardingComplete":false}`
	const other = `{"onboardingComplete":true,"enterpriseOnboardingComplete":true}`
	for _, c := range []struct{ name, host, before, want string }{
		{"host complete", onboardingDone, "", onboardingDone},
		{"host complete, container incomplete", onboardingDone, incomplete, onboardingDone},
		{"host complete, container malformed", onboardingDone, "{", onboardingDone},
		{"container already complete", onboardingDone, other, other},
		{"host not complete", "", "", ""},
		{"host not complete, container incomplete", "", incomplete, incomplete},
	} {
		for _, login := range []string{agyJSON("A", "a"), ""} {
			b := newAgyBox(t)
			if c.before != "" {
				b.put(file, c.before)
			}
			out := "written"
			if login == "" {
				out = ""
			}
			b.sync(login, c.host, out, 0)
			got, _ := os.ReadFile(b.path(file))
			if strings.Join(strings.Fields(string(got)), "") != c.want {
				t.Errorf("%s: got %s, want %s", c.name, got, c.want)
			}
			if s, _ := os.ReadFile(b.path("settings.json")); !strings.Contains(string(s), `["/repo"]`) {
				t.Errorf("%s: settings = %q", c.name, s)
			}
		}
	}
}

func TestPrepareHarnesses_Agy(t *testing.T) {
	e := newHarnessEnv(t)
	login := agyJSON("A", "a")
	agyContainerLogin = func() ([]byte, error) { return []byte(login), nil }
	if err := prepareHarnesses(context.Background(), "c1", resolved("agy", "opencode"), harness.Claude); err != nil {
		t.Fatal(err)
	}
	if got := e.read("events"); got != "check\nagy-auth\n" {
		t.Errorf("events = %q, want one check and agy's login only", got)
	}
	if e.read("agy-stdin") != login || strings.Contains(e.read("argv"), "FAKE-") {
		t.Errorf("stdin %q; the login must not be in argv", e.read("agy-stdin"))
	}
	agyContainerLogin = func() ([]byte, error) { return nil, errors.New("no login") }
	if err := prepareHarnesses(context.Background(), "c1", resolved("agy"), harness.Agy); err != nil {
		t.Errorf("a missing login must not block: %v", err)
	}
	if !strings.Contains(e.read("argv"), "config-only") {
		t.Error("settings not seeded without a login")
	}
}

// The combined script that clones go through, on both logins at once.
func TestRemoveEachScript(t *testing.T) {
	b := newAgyBox(t)
	b.sync(agyJSON("A", "a"), "", "written", 0)
	runAuthScript(t, b.home, fakeCodexAuth)
	codex := filepath.Join(b.home, ".codex", "auth.json")
	argv := []string{"", "-c", removeEachScript, "sh", removeCopiedCodexLoginScript, codex, removeCopiedAgyLoginScript, b.path("")}
	b.run("removed\nremoved", 0, argv...)
	b.run("absent\nabsent", 0, argv...)
}

func TestDisableAgy(t *testing.T) {
	agy, _ := harness.Get(harness.Agy)
	f := newFakeHost(t, true, "y\n")
	if err := saveHarness(harness.Agy, true); err != nil {
		t.Fatal(err)
	}
	f.containers = func() (running, stopped []string, err error) { return []string{"ahjo-a"}, nil, nil }
	var got []string
	f.removeCopiedLogin = func(_ context.Context, name string, id harness.ID) (bool, error) {
		got = append(got, name+" "+string(id))
		return true, nil
	}
	if err := f.disableCommand(agy); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "ahjo-a agy" {
		t.Errorf("removed %q", got)
	}
	for _, want := range []string{"don't expire", "until you revoke", "myaccount.google.com/connections", "removed the copied login"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, f.out)
		}
	}
	if strings.Contains(f.out.String(), "10 days") {
		t.Errorf("Codex's text shown:\n%s", f.out)
	}
}
