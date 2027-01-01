package harness

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
)

const opencodeLoginCmd = "ahjo harness login opencode"

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// opencodeRefusals lists the variables opencode_env may not name. The values
// reach every process of every session, not just opencode, so a name that
// means something to another agent or to the shell would change those too.
// forward_env has no such check and remains the way to insist.
var opencodeRefusals = []struct {
	reason   string
	names    []string
	prefixes []string
	allowed  []string // exceptions to prefixes
}{
	{
		// ANTHROPIC_API_KEY and ANTHROPIC_AUTH_TOKEN outrank the subscription
		// token, and the cloud provider switches outrank both.
		reason:   "it can change which account Claude Code uses, and so move it from your subscription to API billing",
		prefixes: []string{"ANTHROPIC_", "CLAUDE_"},
	},
	{
		// CODEX_API_KEY is documented for `codex exec` and review. OpenAI
		// doesn't document whether codex reads OPENAI_API_KEY, so be safe.
		reason:   "it can change which account or endpoint Codex uses, and so move it from your subscription to API billing",
		prefixes: []string{"OPENAI_", "CODEX_"},
	},
	{
		// GEMINI_API_KEY is safe: agy ignores it unless its settings.json
		// selects the Gemini API. So is GOOGLE_API_KEY: Google documents that
		// agy doesn't read it. Other GOOGLE_* ones only matter with AGY_ADC_AUTH.
		reason:   "it can change which account or endpoint Antigravity uses",
		names:    []string{"GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE"},
		prefixes: []string{"AGY_", "ANTIGRAVITY_", "GEMINI_"},
		allowed:  []string{"GEMINI_API_KEY"},
	},
	{
		reason:   "ahjo manages it",
		prefixes: []string{"AHJO_", "INCUS_", "GH_", "GITHUB_"},
	},
	{
		reason: "it could break the shell and other programs in the container",
		names: []string{
			"PATH", "HOME", "USER", "LOGNAME", "SHELL", "PWD", "OLDPWD", "TMPDIR", "TZ", "LANG", "LANGUAGE",
			"TERM", "COLORTERM", "FORCE_HYPERLINK", "EDITOR", "VISUAL", "PAGER", "CI",
			"ENV", "IFS", "CDPATH", "SHELLOPTS", "PROMPT_COMMAND", "PS1", "PS2", "PS4",
			"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "CURL_HOME", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE",
			"RUBYOPT", "RUBYLIB", "PERL5OPT", "PERL5LIB", "JAVA_TOOL_OPTIONS",
		},
		prefixes: []string{"LD_", "DYLD_", "LC_", "BASH_", "TERM_", "XDG_", "DBUS_", "SSH_", "SSL_", "GIT_", "NODE_", "NPM_", "BUN_", "PYTHON"},
	},
}

// CheckOpencodeEnvName explains why name may not be in opencode_env, or
// returns nil. Case and surrounding whitespace make no difference.
func CheckOpencodeEnvName(name string) error {
	name = strings.TrimSpace(name)
	if !envNameRE.MatchString(name) {
		return errors.New("it is not a valid variable name")
	}
	upper := strings.ToUpper(name)
	for _, r := range opencodeRefusals {
		if slices.Contains(r.allowed, upper) {
			continue
		}
		if slices.Contains(r.names, upper) ||
			slices.ContainsFunc(r.prefixes, func(p string) bool { return strings.HasPrefix(upper, p) }) {
			return errors.New(r.reason)
		}
	}
	return nil
}

// RefusedName is an opencode_env entry that ahjo doesn't act on, and why.
type RefusedName struct{ Name, Reason string }

// OpencodeEnv splits config.toml's opencode_env into the names to forward and
// the refused ones, each trimmed and without duplicates. Users
// edit that file by hand, so this runs on every use, not just on input.
func OpencodeEnv(names []string) (ok []string, refused []RefusedName) {
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if seen[n] {
			continue
		}
		seen[n] = true
		if err := CheckOpencodeEnvName(n); err != nil {
			refused = append(refused, RefusedName{n, err.Error()})
			continue
		}
		ok = append(ok, n)
	}
	return ok, refused
}

// ExportedKeyNote says when name's value comes from ahjo's own environment
// instead of the saved one ("" if none), which tokenstore.Lookup prefers. It
// returns "" when that makes no difference, and never contains a value.
func ExportedKeyNote(name, saved string) string {
	exported := os.Getenv(name)
	switch {
	case exported == "" || exported == saved:
		return ""
	case saved == "":
		return name + " is not saved, only exported in this shell; ahjo run from elsewhere won't have it"
	}
	return name + " is exported in this shell, and that value is used instead of the saved one; unset it to use the saved key"
}

// opencodeHostStatus only reads files, so that it is cheap enough to poll.
func opencodeHostStatus(st *HostStatus) {
	st.KeysOnly, st.Installed = true, true
	c, err := config.Load()
	if err != nil {
		st.Detail = err.Error()
		return
	}
	lookup, err := tokenstore.Resolver()
	if err != nil {
		st.Detail = "could not read the saved keys"
	}
	saved, _ := tokenstore.List() // a read error is already reported above
	names, refused := OpencodeEnv(c.OpencodeEnv)
	var exported []string
	for _, n := range names {
		if note := ExportedKeyNote(n, saved[n]); note != "" {
			exported = append(exported, note)
		}
	}
	var set, unset []string
	for _, n := range names {
		if v, _ := lookup(n); v != "" {
			set = append(set, n)
		} else {
			unset = append(unset, n)
		}
	}
	var notes []string
	if len(set) > 0 {
		st.LoggedIn = true
		notes = append(notes, strings.Join(set, ", "))
	}
	if len(unset) > 0 {
		notes = append(notes, "no value saved for "+strings.Join(unset, ", "))
	}
	notes = append(notes, exported...)
	for _, r := range refused {
		// What else may forward it depends on the repo; attaching says that.
		notes = append(notes, fmt.Sprintf("opencode_env may not name %q: %s", r.Name, r.Reason))
	}
	if len(set) == 0 {
		notes = append(notes, "run `"+opencodeLoginCmd+"`")
	}
	if st.Detail == "" {
		st.Detail = strings.Join(notes, "; ")
	}
}
