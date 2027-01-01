package preflight

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
)

func TestNetworkHardeningProblem(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		p := networkHardeningProblem(incus.NetworkHardeningStatus{EgressFiltered: true, PortIsolated: true}, nil)
		if p.Severity != OK || p.Fix != "" {
			t.Fatalf("got %+v", p)
		}
	})
	t.Run("not hardened", func(t *testing.T) {
		p := networkHardeningProblem(incus.NetworkHardeningStatus{PortIsolated: true, Reason: "no egress ACL"}, nil)
		if p.Severity != Warn || p.Fix != "ahjo update" || !strings.Contains(p.Detail, "no egress ACL") {
			t.Fatalf("got %+v", p)
		}
	})
	t.Run("error", func(t *testing.T) {
		// Status would read OK; the error must still win.
		p := networkHardeningProblem(incus.NetworkHardeningStatus{EgressFiltered: true, PortIsolated: true}, errors.New("boom"))
		if p.Severity != Warn || p.Detail != "boom" {
			t.Fatalf("got %+v", p)
		}
	})
}

func TestPersistedTokenProblem(t *testing.T) {
	const secret = "ghp_s3cr3tTokenValue"
	cases := []struct {
		name        string
		gh, github  string
		wantProblem bool
	}{
		{"both empty", "", "", false},
		{"GH_TOKEN set", secret, "", true},
		{"GITHUB_TOKEN set", "", secret, true},
		{"both set", secret, secret, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, ok := persistedTokenProblem("ahjo-o-r", "o/r", c.gh, c.github)
			if ok != c.wantProblem {
				t.Fatalf("ok = %v, want %v", ok, c.wantProblem)
			}
			if !ok {
				return
			}
			if p.Severity != Warn {
				t.Errorf("severity = %v, want Warn", p.Severity)
			}
			if !strings.Contains(p.Title, "ahjo-o-r") {
				t.Errorf("title %q does not name the container", p.Title)
			}
			if !strings.HasPrefix(p.Fix, "ahjo repo set-token o/r") {
				t.Errorf("fix %q does not name the alias", p.Fix)
			}
			for field, v := range map[string]string{"Title": p.Title, "Detail": p.Detail, "Fix": p.Fix} {
				if strings.Contains(v, secret) {
					t.Errorf("%s leaks the token value: %q", field, v)
				}
			}
		})
	}
}

func TestHarnessProblem(t *testing.T) {
	codex, _ := harness.Get(harness.Codex)
	now := time.Now()
	for _, c := range []struct {
		name     string
		st       harness.HostStatus
		severity Severity
		title    string
		fix      string
	}{
		{"not installed", harness.HostStatus{}, Warn, "not installed", "ahjo harness enable codex"},
		{"not logged in", harness.HostStatus{Installed: true}, Warn, "no usable login", "ahjo harness login codex"},
		{"expired", harness.HostStatus{Installed: true, LoggedIn: true, ExpiresAt: now.Add(-time.Hour)}, Warn, "expired", "ahjo harness login codex"},
		{"ready", harness.HostStatus{Installed: true, LoggedIn: true, ExpiresAt: now.Add(time.Hour)}, OK, "token valid until", ""},
		{"ready, expiry unknown", harness.HostStatus{Installed: true, LoggedIn: true}, OK, "logged in", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := harnessProblem(codex, c.st, now)
			if p.Severity != c.severity || !strings.Contains(p.Title, c.title) || p.Fix != c.fix {
				t.Fatalf("got %+v", p)
			}
		})
	}
}

func TestHarnessProblemOpencode(t *testing.T) {
	h, _ := harness.Get(harness.Opencode)
	p := harnessProblem(h, harness.HostStatus{KeysOnly: true, Installed: true}, time.Now())
	if p.Severity != Warn || !strings.Contains(p.Title, "no saved API keys") || p.Fix != "ahjo harness login opencode" {
		t.Errorf("no keys: %+v", p)
	}
	p = harnessProblem(h, harness.HostStatus{KeysOnly: true, Installed: true, LoggedIn: true, Detail: "A_KEY"}, time.Now())
	if p.Severity != OK || !strings.Contains(p.Title, "A_KEY") || strings.Contains(p.Title, "installed") {
		t.Errorf("keys: %+v", p)
	}
}

// Only enabled and unknown names produce rows, so Claude-only users see no
// change in doctor.
func TestCheckHarnessesRows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if ps := checkHarnesses(); len(ps) != 0 {
		t.Fatalf("no config: got %+v", ps)
	}
	if err := config.SetHarness("newer-agent", true); err != nil {
		t.Fatal(err)
	}
	ps := checkHarnesses()
	if len(ps) != 1 || ps[0].Severity != Warn || !strings.Contains(ps[0].Title, "newer-agent") {
		t.Fatalf("got %+v", ps)
	}
}
