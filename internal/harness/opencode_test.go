package harness

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
)

func TestCheckOpencodeEnvName(t *testing.T) {
	for _, n := range []string{
		"DEEPSEEK_API_KEY", "MOONSHOT_API_KEY", "KIMI_API_KEY", "OPENROUTER_API_KEY", " GROQ_API_KEY ",
		"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY", "OPENCODE_API_KEY", "AZURE_RESOURCE_NAME", "AWS_REGION",
	} {
		if err := CheckOpencodeEnvName(n); err != nil {
			t.Errorf("%q refused: %v", n, err)
		}
	}
	for _, n := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", " anthropic_api_key\t", "Anthropic_Auth_Token", "ANTHROPIC_BASE_URL",
		"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CONFIG_DIR",
		"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY", "CODEX_HOME",
		"AGY_ADC_AUTH", "GOOGLE_GEMINI_BASE_URL",
		"PATH", "HOME", "LD_PRELOAD", "BASH_ENV", "NODE_OPTIONS", "HTTPS_PROXY", "GIT_SSH_COMMAND",
		"GH_TOKEN", "GITHUB_TOKEN", "AHJO_RELAY_ENV",
		"", "A B", "A=B", "A\nB", "1A", "sk-key",
	} {
		if CheckOpencodeEnvName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
}

func TestOpencodeEnv(t *testing.T) {
	ok, refused := OpencodeEnv([]string{" DEEPSEEK_API_KEY", "DEEPSEEK_API_KEY", "anthropic_api_key ", "KIMI_API_KEY"})
	if !slices.Equal(ok, []string{"DEEPSEEK_API_KEY", "KIMI_API_KEY"}) {
		t.Errorf("ok = %q", ok)
	}
	if len(refused) != 1 || refused[0].Name != "anthropic_api_key" || !strings.Contains(refused[0].Reason, "API billing") {
		t.Errorf("refused = %q", refused)
	}
}

func TestHostOpencode(t *testing.T) {
	setup(t, "ok")
	st := Host(Opencode)
	if !st.Installed || !st.KeysOnly || st.LoggedIn || !strings.Contains(st.Detail, opencodeLoginCmd) {
		t.Errorf("no keys: %+v", st)
	}
	for _, n := range []string{"DEEPSEEK_API_KEY", "KIMI_API_KEY", "ANTHROPIC_API_KEY"} {
		if err := config.SetOpencodeEnv(n, true); err != nil {
			t.Fatal(err)
		}
	}
	// A refused name is no key, even with a value.
	if err := tokenstore.Set("ANTHROPIC_API_KEY", fakeAPIKey); err != nil {
		t.Fatal(err)
	}
	if st := Host(Opencode); st.LoggedIn || !strings.Contains(st.Detail, "no value saved for DEEPSEEK_API_KEY, KIMI_API_KEY") {
		t.Errorf("names only: %+v", st)
	}
	if err := tokenstore.Set("DEEPSEEK_API_KEY", fakeAPIKey); err != nil {
		t.Fatal(err)
	}
	st = Host(Opencode)
	if !st.LoggedIn || !strings.HasPrefix(st.Detail, "DEEPSEEK_API_KEY; no value saved for KIMI_API_KEY; opencode_env may not name \"ANTHROPIC_API_KEY\"") {
		t.Errorf("one key: %+v", st)
	}
	assertNoSecret(t, st.Detail)

	// Exported values win over saved ones, and that must be visible.
	t.Setenv("DEEPSEEK_API_KEY", fakeAPIKey+"2")
	t.Setenv("KIMI_API_KEY", fakeAPIKey+"3")
	st = Host(Opencode)
	if !strings.Contains(st.Detail, "DEEPSEEK_API_KEY is exported in this shell, and that value is used") ||
		!strings.Contains(st.Detail, "KIMI_API_KEY is not saved, only exported") {
		t.Errorf("exported: %+v", st)
	}
	assertNoSecret(t, st.Detail)
	t.Setenv("DEEPSEEK_API_KEY", fakeAPIKey)
	if st := Host(Opencode); strings.Contains(st.Detail, "DEEPSEEK_API_KEY is exported") {
		t.Errorf("same value: %+v", st)
	}

	// Nothing to install or log in to on the host.
	if InstallHost(io.Discard, Opencode) == nil || LoginHost(io.Discard, Opencode) == nil {
		t.Error("host install or login accepted")
	}
}
