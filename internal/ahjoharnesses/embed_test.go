package ahjoharnesses_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/lasselaakkonen/ahjo/internal/ahjoharnesses"
	"github.com/lasselaakkonen/ahjo/internal/devcontainer"
	"github.com/lasselaakkonen/ahjo/internal/harness"
)

func materialize(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	if err := ahjoharnesses.Materialize(dst); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	return dst
}

func TestFeatureIsValid(t *testing.T) {
	dst := materialize(t)
	meta, err := devcontainer.ReadMetadata(dst, ahjoharnesses.FeatureID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ID != ahjoharnesses.FeatureID {
		t.Errorf("id = %q, want %q", meta.ID, ahjoharnesses.FeatureID)
	}
	scripts, _ := filepath.Glob(filepath.Join(dst, "*.sh"))
	if len(scripts) != 4 {
		t.Fatalf("scripts = %v, want install.sh, vendor-install.sh, codex-config.sh and agy-config.sh", scripts)
	}
	for _, s := range scripts {
		if out, err := exec.Command("bash", "-n", s).CombinedOutput(); err != nil {
			t.Errorf("bash -n %s: %v\n%s", s, err, out)
		}
	}
}

// Every optional harness in the registry needs an installer, and claude must
// not have one. Text only: running an installer would download and install.
func TestInstallScriptCoversRegistry(t *testing.T) {
	b, err := ahjoharnesses.FeatureFS.ReadFile("feature/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	for _, h := range harness.All() {
		has := strings.Contains(script, string(h.ID)+") install_"+string(h.ID))
		if want := h.ID != harness.Claude; has != want {
			t.Errorf("%s: has installer = %v, want %v", h.ID, has, want)
		}
	}
}

// Runs vendor-install.sh with a fake curl that "downloads" a harmless script.
// Never through a login shell, which could reset PATH to the real curl.
func TestCodexInstallScript(t *testing.T) {
	testVendorInstall(t, "codex", "https://chatgpt.com/codex/install.sh", "1 /")
}

func TestAgyInstallScript(t *testing.T) {
	testVendorInstall(t, "agy", "https://antigravity.google/cli/install.sh", " /")
}

func TestOpencodeInstallScript(t *testing.T) {
	home := testVendorInstall(t, "opencode", "https://opencode.ai/install", " /")
	if b, _ := os.ReadFile(filepath.Join(home, "args")); string(b) != "--no-modify-path version=\n" {
		t.Errorf("args = %q", b)
	}
}

// testVendorInstall expects the installer from url to see ranPrefix, which is
// CODEX_NON_INTERACTIVE and the start of CURL_HOME, and returns its HOME.
func testVendorInstall(t *testing.T, id, url, ranPrefix string) string {
	t.Helper()
	script := filepath.Join(materialize(t), "vendor-install.sh")
	run := func(t *testing.T, curlExit string) (home string, err error) {
		home = t.TempDir()
		bin := t.TempDir()
		fake := `#!/bin/sh
cp "$CURL_HOME/.curlrc" "$HOME/seen-curlrc"
echo "$*" >"$HOME/curl-args"
while [ "$1" != -o ]; do shift; done
echo 'echo "$CODEX_NON_INTERACTIVE $CURL_HOME" >"$HOME/ran"; echo "$* version=$VERSION" >"$HOME/args"' >"$2"
exit ` + curlExit + "\n"
		if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".curlrc"), []byte("proxy = p:1"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", script, id)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + home, "VERSION=9", "TMPDIR=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		return home, err
	}

	home, err := run(t, "0")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "curl-args")); !strings.Contains(string(b), " "+url+" ") {
		t.Errorf("curl args = %q, want %s", b, url)
	}
	ran, _ := os.ReadFile(filepath.Join(home, "ran"))
	if !strings.HasPrefix(string(ran), ranPrefix) {
		t.Errorf("installer env = %q, want non-interactive and CURL_HOME set", ran)
	}
	if _, err := os.Stat(strings.TrimSpace(strings.TrimPrefix(string(ran), strings.TrimSuffix(ranPrefix, "/")))); !os.IsNotExist(err) {
		t.Errorf("temp dir left behind: %v", err)
	}
	rc, _ := os.ReadFile(filepath.Join(home, "seen-curlrc"))
	for _, want := range []string{"proxy = p:1\n", "connect-timeout", "speed-limit", "speed-time", "retry = "} {
		if !strings.Contains(string(rc), want) {
			t.Errorf("curlrc lacks %q:\n%s", want, rc)
		}
	}

	okHome := home
	home, err = run(t, "28")
	if err == nil {
		t.Error("failed download reported success")
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); !os.IsNotExist(err) {
		t.Error("ran an installer whose download failed")
	}
	return okHome
}

// Only selections that install nothing are executed.
func TestInstallScriptSelection(t *testing.T) {
	dst := materialize(t)
	for sel, wantOK := range map[string]bool{"": true, "claude": true, "bogus": false} {
		cmd := exec.Command("bash", filepath.Join(dst, "install.sh"))
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HARNESSES=" + sel,
			"_REMOTE_USER=nobody", "_REMOTE_USER_HOME=" + t.TempDir(),
		}
		out, err := cmd.CombinedOutput()
		if (err == nil) != wantOK {
			t.Errorf("HARNESSES=%q: err = %v, want ok = %v\n%s", sel, err, wantOK, out)
		}
	}
}

func TestCodexConfig(t *testing.T) {
	script := filepath.Join(materialize(t), "codex-config.sh")
	home := t.TempDir()
	run := func() {
		t.Helper()
		cmd := exec.Command("bash", script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("codex-config.sh: %v\n%s", err, out)
		}
	}
	cfg := filepath.Join(home, ".codex", "config.toml")

	run()
	var got struct {
		Store    string `toml:"cli_auth_credentials_store"`
		Approval string `toml:"approval_policy"`
		Sandbox  string `toml:"sandbox_mode"`
		Projects map[string]struct {
			Trust string `toml:"trust_level"`
		} `toml:"projects"`
	}
	if _, err := toml.DecodeFile(cfg, &got); err != nil {
		t.Fatal(err)
	}
	if got.Store != "file" || got.Approval != "never" || got.Sandbox != "danger-full-access" || got.Projects["/repo"].Trust != "trusted" {
		t.Errorf("config = %+v", got)
	}

	if err := os.WriteFile(cfg, []byte("# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run()
	if b, _ := os.ReadFile(cfg); string(b) != "# mine\n" {
		t.Errorf("existing config overwritten: %q", b)
	}
}

func TestAgyConfig(t *testing.T) {
	script := filepath.Join(materialize(t), "agy-config.sh")
	home := t.TempDir()
	run := func() {
		t.Helper()
		cmd := exec.Command("bash", script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("agy-config.sh: %v\n%s", err, out)
		}
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	cfg := filepath.Join(dir, "settings.json")
	run()
	var got map[string]any
	b, _ := os.ReadFile(cfg)
	if err := json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(got, map[string]any{"trustedWorkspaces": []any{"/repo"}}) {
		t.Errorf("settings = %s, %v", b, err)
	}
	// The wizard asks for consent, so nothing may mark it completed here.
	if _, err := os.Stat(filepath.Join(dir, "cache")); !os.IsNotExist(err) {
		t.Errorf("cache dir: %v", err)
	}
	if err := os.WriteFile(cfg, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	run()
	if b, _ := os.ReadFile(cfg); string(b) != "{}" {
		t.Errorf("existing settings overwritten: %q", b)
	}
}
