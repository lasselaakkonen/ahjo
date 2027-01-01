package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/lasselaakkonen/ahjo/internal/initflow"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
)

// loginShell prefixes every host command. The installers put their binaries in
// ~/.local/bin, which is typically only on PATH after shell init runs.
// Overridden in tests, because a login shell may reset PATH.
var loginShell = []string{"bash", "-lc"}

// runShell runs an interactive or streaming host command. Overridden in tests.
var runShell = initflow.RunShell

// shellArgv is the argv running script in the login shell, with args as $1….
func shellArgv(script string, args ...string) []string {
	argv := append(append([]string(nil), loginShell...), script, "ahjo")
	return append(argv, args...)
}

func onPath(binary string) bool {
	argv := shellArgv(`command -v "$1" >/dev/null 2>&1`, binary)
	return exec.Command(argv[0], argv[1:]...).Run() == nil
}

// HostStatus is what init, `ahjo harness list` and doctor show about a
// harness on the host (the machine running Incus).
type HostStatus struct {
	Installed bool // nothing to install here; always true with KeysOnly
	LoggedIn  bool // a login, or with KeysOnly an API key, that ahjo can pass to containers exists
	// KeysOnly mirrors Harness.KeysOnly: there is no host CLI to talk about.
	KeysOnly  bool
	ExpiresAt time.Time // zero when unknown or not applicable
	Detail    string    // short human explanation; never contains a secret
	// ReplacesLogin means LoginHost would overwrite a login that ahjo can't
	// pass on, such as an API key. Ask the user first; Detail says what it is.
	ReplacesLogin bool
	// ReplacesAPIKey means ahjo can pass the login on, but the same file holds
	// an API key that LoginHost would overwrite. Only logging in again needs
	// to ask about it.
	ReplacesAPIKey bool
}

// Host reports h's state on this host.
func Host(id ID) HostStatus {
	h, ok := Get(id)
	if !ok {
		return HostStatus{Detail: "unknown harness"}
	}
	st := hostStatus(h, onPath(h.Binary))
	// Kept out of hostStatus, which only reads files: this starts agy.
	if id == Agy && st.Installed && !st.LoggedIn && agyKeyringLogin() {
		st.Detail = agyKeyringDetail
	}
	return st
}

// LoggedIn is Host's LoggedIn without the login shell, cheap enough for
// `ahjo top` to ask on every refresh. It assumes the CLI is installed, so an
// expired login that only an installed CLI could renew counts as logged in.
func LoggedIn(id ID) bool {
	h, ok := Get(id)
	return ok && hostStatus(h, true).LoggedIn
}

// hostStatus must only read files: it runs every couple of seconds while
// `ahjo top` is open. Starting processes or renewing a login belongs elsewhere.
func hostStatus(h Harness, installed bool) HostStatus {
	st := HostStatus{Installed: installed}
	switch h.ID {
	case Claude:
		if v, _ := tokenstore.Lookup(tokenstore.TokenEnv); v != "" {
			st.LoggedIn = true
		} else {
			st.Detail = "no " + tokenstore.TokenEnv + "; run `ahjo init`"
		}
	case Codex:
		codexHostStatus(&st)
	case Agy:
		agyHostStatus(&st)
	case Opencode:
		opencodeHostStatus(&st)
	}
	if !st.Installed && st.Detail == "" {
		st.Detail = "not installed"
	}
	return st
}

func codexHostStatus(st *HostStatus) {
	login, err := readCodexLogin()
	switch {
	case errors.Is(err, os.ErrNotExist):
		if st.Installed {
			st.Detail = "no login file; a login held in the system keyring can't be copied, so log in again with `" + codexLoginCmd + "`"
		}
		return
	case errors.Is(err, errCodexAPIKey), errors.Is(err, errCodexOtherLogin),
		errors.Is(err, errCodexNoExpiry), errors.Is(err, errCodexUnsafe):
		st.ReplacesLogin = true
		st.Detail = fmt.Sprintf("%v; `%s` replaces it with a ChatGPT login", err, codexLoginCmd)
		return
	case err != nil:
		st.Detail = fmt.Sprintf("%v; run `%s`", err, codexLoginCmd)
		return
	}
	st.ExpiresAt = login.expires
	switch {
	case login.valid():
		st.LoggedIn = true
	case st.Installed && login.renewable:
		// Normal after the host has been idle for a while.
		st.LoggedIn = true
		st.Detail = "access token expired; ahjo renews it on the next attach"
	default:
		st.Detail = "login expired; run `" + codexLoginCmd + "`"
		if login.hasAPIKey {
			st.ReplacesLogin = true
			st.Detail = "ChatGPT login expired, but the file also holds an API key; `" + codexLoginCmd + "` replaces both"
		}
	}
	st.ReplacesAPIKey = st.LoggedIn && login.hasAPIKey
}

// InstallHost installs (or refreshes) h's CLI on this host.
func InstallHost(out io.Writer, id ID) error {
	h, ok := Get(id)
	if !ok {
		return fmt.Errorf("unknown harness %q", id)
	}
	// Without pipefail a failed download feeds an empty script to the shell,
	// which succeeds.
	var script string
	switch id {
	case Claude:
		script = "set -o pipefail; curl -fsSL https://claude.ai/install.sh | bash"
	case Codex:
		script = "set -o pipefail; curl -fsSL https://chatgpt.com/codex/install.sh | CODEX_NON_INTERACTIVE=1 sh"
	case Agy:
		// The installer does nothing when agy exists, hence `agy update`.
		script = "set -o pipefail; if command -v agy >/dev/null 2>&1; then agy update; " +
			"else curl -fsSL https://antigravity.google/cli/install.sh | bash; fi"
	default:
		return fmt.Errorf("no host installer for %s", h.Name)
	}
	if err := runShell(out, "", shellArgv(script)...); err != nil {
		return fmt.Errorf("install %s: %w", h.Name, err)
	}
	if !onPath(h.Binary) {
		return fmt.Errorf("%s still not on PATH after install; open a fresh shell and try again", h.Binary)
	}
	return nil
}

// LoginHost runs h's interactive, browserless login on this host. KeysOnly
// harnesses have none.
func LoginHost(out io.Writer, id ID) error {
	switch id {
	case Claude:
		return errors.New("the Claude Code login is set up by `ahjo init` (its setup-token step)")
	case Codex:
		return loginCodex(out)
	case Agy:
		return loginAgy(out)
	}
	return fmt.Errorf("no host login for %q", id)
}

func loginCodex(out io.Writer) error {
	dir, err := codexHome()
	if err != nil {
		return err
	}
	// codex refuses a CODEX_HOME that doesn't exist.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Otherwise a renewal running now could save the old account's tokens over
	// the new login. Renewals that start meanwhile give up waiting on their own.
	lock, err := lockCodexRenew(context.Background())
	if err != nil {
		return fmt.Errorf("can't log in to Codex yet: %w; try again in a few minutes", err)
	}
	defer lock.Close()

	fmt.Fprintln(out, "Device code login must be enabled in ChatGPT first: Settings → Security → device code login.")
	if err := runShell(out, "", shellArgv(codexScript+" login --device-auth", dir)...); err != nil {
		return fmt.Errorf("codex login: %w", err)
	}
	if _, err := readCodexLogin(); err != nil {
		return fmt.Errorf("codex login finished, but left no login ahjo can use: %w", err)
	}
	return nil
}

// CodexContainerAuth returns the auth.json to place in a container: the host's
// login with the refresh token removed, renewed first when close to expiry.
// warning is a user-facing note about a non-fatal problem. An error means there
// is nothing usable to pass on. Neither ever contains a secret.
func CodexContainerAuth(ctx context.Context) (authJSON []byte, warning string, err error) {
	return codexContainerAuth(ctx)
}
