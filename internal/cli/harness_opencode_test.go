package cli

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/ahjocontainer"
	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/registry"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
)

// opencodeHost uses the real status over a temp HOME; keys are the masked answers.
func opencodeHost(t *testing.T, input string, keys ...string) (*fakeHost, harness.Harness) {
	t.Helper()
	f := newFakeHost(t, true, input)
	f.supported = resolved("opencode")
	f.status = harness.Host
	f.readKey = func(string) (string, error) {
		if len(keys) == 0 {
			t.Error("unexpected key prompt")
			return "", errors.New("unexpected")
		}
		k := keys[0]
		keys = keys[1:]
		return k, nil
	}
	h, _ := harness.Get(harness.Opencode)
	return f, h
}

// opencodeHostKeepingHome is opencodeHost in the HOME already set.
func opencodeHostKeepingHome(t *testing.T, input string, keys ...string) (*fakeHost, harness.Harness) {
	t.Helper()
	home := os.Getenv("HOME")
	f, h := opencodeHost(t, input, keys...)
	t.Setenv("HOME", home)
	return f, h
}

func opencodeEnv(t *testing.T) []string {
	t.Helper()
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c.OpencodeEnv
}

const down = "\x1b[B"

func TestOpencodeMenu(t *testing.T) {
	// DeepSeek, OpenRouter (then skipped), and two names of our own.
	f, h := opencodeHost(t, " "+down+down+down+" "+down+" \ranthropic_api_key\ngroq_api_key\n\n", "SECRET-ds", "", "SECRET-gq")
	if err := f.enableCommand(h); err != nil {
		t.Fatal(err)
	}
	if got := opencodeEnv(t); !slices.Equal(got, []string{"DEEPSEEK_API_KEY", "GROQ_API_KEY"}) {
		t.Errorf("opencode_env = %q", got)
	}
	if v, _, _ := tokenstore.Get("DEEPSEEK_API_KEY"); v != "SECRET-ds" {
		t.Error("key not saved")
	}
	out := f.out.String()
	for _, want := range []string{"skipped OPENROUTER_API_KEY", "API billing"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SECRET") || strings.Contains(out, "not installed") || len(f.calls) != 0 {
		t.Errorf("calls %q, output:\n%s", f.calls, out)
	}

	// again runs the menu with keys pressed; an unexpected key prompt fails.
	again := func(pressed string, keys ...string) string {
		t.Helper()
		g, h := opencodeHostKeepingHome(t, pressed, keys...)
		if err := g.loginCommand(h); err != nil {
			t.Fatal(err)
		}
		return g.out.String()
	}
	stored := func(name string) string { v, _, _ := tokenstore.Get(name); return v }

	// Enter alone changes nothing, and what is in use starts ticked.
	out = again("\r")
	for _, want := range []string{"[x] DeepSeek", "[x] Other          GROQ_API_KEY  (key saved)", "[ ] OpenRouter"} {
		if !strings.Contains(out, want) {
			t.Errorf("menu lacks %q:\n%s", want, out)
		}
	}
	if got := opencodeEnv(t); len(got) != 2 {
		t.Errorf("Enter changed opencode_env to %q", got)
	}

	// Unticking stops using a key but keeps it; ticking again needs no prompt.
	again(" \r")
	if got := opencodeEnv(t); !slices.Equal(got, []string{"GROQ_API_KEY"}) || stored("DEEPSEEK_API_KEY") != "SECRET-ds" {
		t.Errorf("after unticking: opencode_env = %q, key kept = %v", got, stored("DEEPSEEK_API_KEY") != "")
	}
	again(" \r")
	if got := opencodeEnv(t); !slices.Contains(got, "DEEPSEEK_API_KEY") {
		t.Errorf("after ticking again: opencode_env = %q", got)
	}

	// r replaces a saved key, or keeps it when nothing is entered.
	if out = again("r\r", "SECRET-new"); stored("DEEPSEEK_API_KEY") != "SECRET-new" || strings.Contains(out, "SECRET") {
		t.Error("key not replaced, or shown")
	}
	if again("r\r", ""); stored("DEEPSEEK_API_KEY") != "SECRET-new" {
		t.Error("empty answer replaced the key")
	}
}

func TestInitAgyAndOpencode(t *testing.T) {
	f := newFakeHost(t, true, "\n\n")
	f.supported = harness.All()[2:]
	f.st = harness.HostStatus{Installed: true, LoggedIn: true}
	f.runInit(t, "")
	out := f.out.String()
	for _, want := range []string{"Use Antigravity in ahjo containers? [y/N]", "every container, for all repos", "until you revoke it", "Enable OpenCode? [y/N]"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if enabled, _, _ := loadHarnesses(); len(enabled) != 1 {
		t.Errorf("Enter enabled %s", harnessNames(enabled))
	}

	f.runInit(t, "agy,opencode")
	if enabled, _, _ := loadHarnesses(); len(enabled) != 3 || strings.Count(f.out.String(), "until you revoke it") != 2 {
		t.Errorf("flag: %s\n%s", harnessNames(enabled), f.out)
	}
	// update never runs an installer for opencode.
	f.calls = nil
	if err := f.updateStep().Action(f.out); err != nil || !slices.Equal(f.calls, []string{"install agy"}) {
		t.Errorf("update: %v, calls %q", err, f.calls)
	}
}

func TestBranchEnv_Opencode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "bad")
	for _, n := range []string{"DEEPSEEK_API_KEY", " anthropic_api_key", "ANTHROPIC_API_KEY", "PATH"} {
		if err := config.SetOpencodeEnv(n, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := tokenstore.Set("DEEPSEEK_API_KEY", "ds"); err != nil {
		t.Fatal(err)
	}
	env, skip, err := branchEnv("c1", nil)
	if err != nil || env["DEEPSEEK_API_KEY"] != "" || len(skip.Refused) != 0 {
		t.Errorf("disabled: key forwarded = %v, skip %+v, %v", env["DEEPSEEK_API_KEY"] != "", skip, err)
	}
	if err := saveHarness(harness.Opencode, true); err != nil {
		t.Fatal(err)
	}
	env, skip, err = branchEnv("c1", nil)
	if err != nil || env["DEEPSEEK_API_KEY"] != "ds" || len(skip.Refused) != 3 {
		t.Errorf("enabled: key forwarded = %v, skip %+v, %v", env["DEEPSEEK_API_KEY"] == "ds", skip, err)
	}
	for _, n := range []string{"ANTHROPIC_API_KEY", "anthropic_api_key", "PATH"} {
		if _, ok := env[n]; ok {
			t.Errorf("%s forwarded", n)
		}
	}
	var b strings.Builder
	skip.report(&b)
	if strings.Count(b.String(), "not forwarding") != 3 {
		t.Errorf("report:\n%s", b.String())
	}
}

func TestDisableOpencode(t *testing.T) {
	for answer, deleted := range map[string]bool{"\n": false, "y\n": true} {
		f, h := opencodeHost(t, answer)
		reg := &registry.Registry{Repos: []registry.Repo{{Name: "r", ApprovedForwardEnv: []string{"REPO_KEY"}}}}
		if err := reg.Save(); err != nil {
			t.Fatal(err)
		}
		if err := (&config.Config{Harnesses: []string{"opencode"}, ForwardEnv: []string{"SHARED_KEY"},
			OpencodeEnv: []string{" ONLY_KEY", "SHARED_KEY", "REPO_KEY", "GH_TOKEN"}}).Save(); err != nil {
			t.Fatal(err)
		}
		all := []string{"ONLY_KEY", "SHARED_KEY", "REPO_KEY", "GH_TOKEN"}
		for _, n := range all {
			if err := tokenstore.Set(n, "SECRET"); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.disableCommand(h); err != nil {
			t.Fatal(err)
		}
		saved, _ := tokenstore.List()
		for _, n := range all {
			if _, ok := saved[n]; ok == (deleted && n == "ONLY_KEY") {
				t.Errorf("answer %q: %s saved = %v", answer, n, ok)
			}
		}
		if enabled, _, _ := loadHarnesses(); len(enabled) != 1 || strings.Contains(f.out.String(), "SECRET") {
			t.Errorf("still enabled, or a value printed:\n%s", f.out)
		}
	}
}

func TestBranchEnv_RefusedButStillForwarded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	reg := &registry.Registry{Repos: []registry.Repo{{Name: "o-r", Aliases: []string{"o/r"}, BaseContainerName: "c1",
		ApprovedForwardEnv: []string{"OPENAI_API_KEY"}}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := (&config.Config{Harnesses: []string{"opencode"}, ForwardEnv: []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY"},
		OpencodeEnv: []string{" ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY", "GITHUB_TOKEN", "CLAUDE_CONFIG_DIR"}}).Save(); err != nil {
		t.Fatal(err)
	}
	// CODEX_API_KEY has no value anywhere, so it isn't forwarded after all.
	for _, n := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CLAUDE_CONFIG_DIR"} {
		if err := tokenstore.Set(n, "SECRET"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"ANTHROPIC_API_KEY", "GH_TOKEN"} {
		if err := tokenstore.SetAt(paths.SlugEnvPath("o-r"), n, "SECRET"); err != nil {
			t.Fatal(err)
		}
	}
	dc := &ahjocontainer.Config{}
	dc.Customizations.Ahjo.ForwardEnv = []string{"OPENAI_API_KEY"}
	env, skip, err := branchEnv("c1", dc)
	if err != nil || env["ANTHROPIC_API_KEY"] == "" || env["OPENAI_API_KEY"] == "" {
		t.Fatalf("forwarding changed: %v", err)
	}
	var b strings.Builder
	skip.report(&b)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 5 || strings.Contains(b.String(), "SECRET") {
		t.Fatalf("report:\n%s", b.String())
	}
	for i, want := range []string{
		"IS still forwarded, by forward_env in config.toml, with the value from the repo's own env file",
		"IS still forwarded, by the names approved for this repo",
		"not forwarding \"CODEX_API_KEY\"",
		"IS still forwarded, by ahjo itself",
		"not forwarding \"CLAUDE_CONFIG_DIR\"",
	} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %s\nwant %q", i, lines[i], want)
		}
	}
}

func TestOpencodeMenu_ExportedKeyWins(t *testing.T) {
	for exported, warns := range map[string]bool{"SECRET-shell": true, "SECRET-saved": false, "": false} {
		f, h := opencodeHost(t, " \r", "SECRET-saved")
		t.Setenv("DEEPSEEK_API_KEY", exported)
		if err := f.loginCommand(h); err != nil {
			t.Fatal(err)
		}
		out := f.out.String()
		if strings.Contains(out, "warn: DEEPSEEK_API_KEY is exported") != warns || strings.Contains(out, "SECRET") {
			t.Errorf("exported %v:\n%s", exported != "", out)
		}
		f.out.Reset()
		if err := f.list(); err != nil {
			t.Fatal(err)
		}
		if out := f.out.String(); strings.Contains(out, "DEEPSEEK_API_KEY is exported") != warns || strings.Contains(out, "SECRET") {
			t.Errorf("list, exported %v:\n%s", exported != "", out)
		}
	}
}

// Through the real launch, with a fake incus.
func TestRunHarness_WarnsWithoutOpencodeKey(t *testing.T) {
	const warning = "OpenCode has no API key to use"
	for _, c := range []struct {
		name, key string
		launch    harness.ID
		want      bool
	}{
		{"opencode without a key", "", harness.Opencode, true},
		{"opencode with a saved key", "DEEPSEEK_API_KEY", harness.Opencode, false},
		{"opencode with a forward_env key", "GROQ_API_KEY", harness.Opencode, false},
		{"claude without a key", "", harness.Claude, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newHarnessEnv(t)
			saveTestRepo(t, e, testBase+" Running\n"+testBranch+" Running\n")
			if err := (&config.Config{Harnesses: []string{"opencode"}, ForwardEnv: []string{"GROQ_API_KEY"},
				OpencodeEnv: []string{"DEEPSEEK_API_KEY"}}).Save(); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DEEPSEEK_API_KEY", "")
			t.Setenv("GROQ_API_KEY", "")
			if c.key != "" {
				if err := tokenstore.Set(c.key, "SECRET"); err != nil {
					t.Fatal(err)
				}
			}
			out := captureOutput(t, func() {
				if err := runHarness(context.Background(), c.launch, "o/r@feat", false, false, ""); err != nil {
					t.Error(err)
				}
			})
			if strings.Contains(out, warning) != c.want || strings.Contains(out, "SECRET") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}
