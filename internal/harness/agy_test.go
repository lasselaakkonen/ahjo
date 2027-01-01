package harness

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func agyDoc(refresh, access string) string {
	return fmt.Sprintf(`{"token":{"access_token":"%s-SECRET","token_type":"Bearer","refresh_token":"%s-SECRET","expiry":"2026-01-01T00:00:00Z"},"auth_method":"consumer","id_token_email":"x@example.com"}`, access, refresh)
}

// putAgy writes a file under agyHome, last written age ago.
func putAgy(t *testing.T, name, body string, age time.Duration) {
	t.Helper()
	dir, err := agyHome()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// fakeAgy puts an `agy` on PATH that logs its arguments and runs body.
func fakeAgy(t *testing.T, body string) (calls func() string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" >>'" + bin + "/log'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return func() string { b, _ := os.ReadFile(filepath.Join(bin, "log")); return string(b) }
}

func TestAgySource(t *testing.T) {
	const old, recent = time.Hour, time.Minute
	type file struct {
		refresh string // "" = absent, "bad" = broken JSON, "none" = no refresh token
		age     time.Duration
	}
	for _, c := range []struct {
		name           string
		plain, unified file
		session        bool
		want           string // access token prefix; "" = no login
		ambiguous      bool
	}{
		{"nothing", file{}, file{}, false, "", false},
		{"plain only", file{"A", old}, file{}, false, "plain", false},
		{"unified and session", file{}, file{"A", old}, true, "unified", false},
		{"unified without session", file{}, file{"A", old}, false, "", false},
		{"session alone", file{}, file{}, true, "", false},
		{"same login, refreshed since", file{"A", old}, file{"A", recent}, false, "plain", false},
		{"same login, all three", file{"A", old}, file{"A", recent}, true, "plain", false},
		{"new account through D-Bus", file{"B", recent}, file{"A", old}, true, "plain", true},
		{"new account without D-Bus", file{"A", old}, file{"B", recent}, true, "unified", true},
		{"newer unified without session is no login", file{"A", old}, file{"B", recent}, false, "plain", false},
		{"broken plain", file{"bad", recent}, file{"A", old}, true, "unified", false},
		{"broken unified", file{"A", old}, file{"bad", recent}, true, "plain", false},
		{"plain without refresh token", file{"none", old}, file{}, false, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			setup(t, "ok")
			fakeAgy(t, "exit 1")
			put := func(name, access string, f file) {
				switch f.refresh {
				case "":
				case "bad":
					putAgy(t, name, `{"token":{"refresh_token":"SECRET`, f.age)
				case "none":
					putAgy(t, name, `{"token":{"access_token":"SECRET"}}`, f.age)
				default:
					putAgy(t, name, agyDoc(f.refresh, access), f.age)
				}
			}
			put(agyPlainFile, "plain", c.plain)
			put(agyUnifiedFile, "unified", c.unified)
			if c.session {
				putAgy(t, agySessionFile, "opaque-SECRET", old)
			}

			got, err := AgyContainerLogin()
			if (err == nil) != (c.want != "") || !strings.Contains(string(got), c.want+"-SECRET") && c.want != "" {
				t.Errorf("login = %q, %v; want %q", got, err, c.want)
			}
			if err != nil && (strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), agyLoginCmd)) {
				t.Errorf("err = %v", err)
			}
			st := Host(Agy)
			if st.LoggedIn != (c.want != "") || strings.Contains(st.Detail, "SECRET") ||
				strings.Contains(st.Detail, "two different logins") != c.ambiguous {
				t.Errorf("status = %+v", st)
			}
			if !st.LoggedIn && !strings.Contains(st.Detail, agyLoginCmd) {
				t.Errorf("no advice: %+v", st)
			}
		})
	}
}

// Polled by `ahjo top`, so it must not start agy or anything else.
func TestAgyStatusOnlyReadsFiles(t *testing.T) {
	setup(t, "ok")
	calls := fakeAgy(t, "exit 0")
	st := HostStatus{Installed: true}
	agyHostStatus(&st)
	if calls() != "" || st.LoggedIn {
		t.Errorf("calls %q, status %+v", calls(), st)
	}
	// Host may ask agy, and then names the keyring.
	if st := Host(Agy); st.LoggedIn || !strings.Contains(st.Detail, "system keyring") || calls() != "login --status\n" {
		t.Errorf("calls %q, status %+v", calls(), st)
	}
}

func TestLoginAgy(t *testing.T) {
	for _, c := range []struct {
		name, signedIn string
		before, writes bool
		wantErr, note  string
	}{
		{"writes a file", "1", false, true, "", ""},
		{"no file", "1", false, false, "no login file was written", ""},
		{"kept in the keyring", "0", false, false, "system keyring", ""},
		{"stale file unchanged", "0", true, false, "", "did not change"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setup(t, "ok")
			fakeAgy(t, "exit "+c.signedIn)
			if c.before {
				putAgy(t, agyPlainFile, agyDoc("A", "a"), time.Hour)
			}
			var argv []string
			set(t, &runShell, func(_ io.Writer, _ string, a ...string) error {
				argv = a
				if c.writes {
					putAgy(t, agyPlainFile, agyDoc("B", "b"), 0)
				}
				return nil
			})
			var out bytes.Buffer
			err := LoginHost(&out, Agy)
			if (err != nil) != (c.wantErr != "") || err != nil && !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want %q", err, c.wantErr)
			}
			if strings.Contains(out.String(), "did not change") != (c.note != "") {
				t.Errorf("output %q", out.String())
			}
			if argv[2] != "exec agy login --no-browser" {
				t.Errorf("argv = %q", argv)
			}
		})
	}
}

// Only a wizard the user completed on this host may be passed on.
func TestAgyOnboarding(t *testing.T) {
	const done = `{"consumerOnboardingComplete":true,"enterpriseOnboardingComplete":false,"onboardingComplete":true}`
	for name, c := range map[string]struct{ body, want string }{
		"complete":             {done, done},
		"other fields dropped": {`{"onboardingComplete":true,"consumerOnboardingComplete":true,"account":"x"}`, done},
		"incomplete":           {strings.ReplaceAll(done, "true", "false"), ""},
		"only consumer":        {`{"consumerOnboardingComplete":true}`, ""},
		"missing":              {"", ""},
		"malformed":            {done[:len(done)-1], ""},
		"trailing data":        {done + done, ""},
		"wrong type":           {`{"onboardingComplete":"true"}`, ""},
		"array":                {`[true]`, ""},
		"null":                 {`null`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			setup(t, "ok")
			if c.body != "" {
				putAgy(t, "cache/onboarding.json", c.body, 0)
			}
			if got := AgyOnboarding(); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if hint := FirstRunHint(Agy); (hint == "") != (c.want != "") {
				t.Errorf("hint = %q", hint)
			}
		})
	}
	if hint := FirstRunHint(Codex); hint != "" {
		t.Errorf("codex hint = %q", hint)
	}
}

func TestInstallHostAgyUpdates(t *testing.T) {
	setup(t, "ok")
	calls := fakeAgy(t, "")
	// The real script, with an existing agy: it must not download anything.
	curl := t.TempDir()
	if err := os.WriteFile(filepath.Join(curl, "curl"), []byte("#!/bin/sh\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", curl+":"+os.Getenv("PATH"))
	set(t, &runShell, func(_ io.Writer, _ string, a ...string) error {
		return exec.Command(a[0], a[1:]...).Run()
	})
	if err := InstallHost(io.Discard, Agy); err != nil {
		t.Fatal(err)
	}
	if calls() != "update\n" {
		t.Errorf("calls = %q", calls())
	}
}
