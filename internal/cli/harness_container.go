package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lasselaakkonen/ahjo/internal/ahjoharnesses"
	"github.com/lasselaakkonen/ahjo/internal/devcontainer"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/registry"
)

// harnessExecTimeout bounds the short in-container checks and login writes, so
// an unresponsive container can't hang the attach.
const harnessExecTimeout = 30 * time.Second

// Seams: the first two read (and may renew) the real host logins, the third
// downloads an installer. Tests must never reach any of them.
var (
	codexContainerAuth = harness.CodexContainerAuth
	agyContainerLogin  = harness.AgyContainerLogin
	applyHarness       = devcontainer.ApplyHarness
)

// prepareHarnesses makes every enabled harness usable in a running container,
// whichever one is being launched: that is what lets Claude call Codex. It only
// fails when the harness being launched can't be installed, or on Ctrl-C.
//
// Claude is installed by ahjo-runtime and gets its login through forward_env,
// so with nothing else enabled this makes no incus calls.
func prepareHarnesses(ctx context.Context, container string, enabled []harness.Harness, launch harness.ID) error {
	var optional []harness.Harness
	for _, h := range enabled {
		if h.ID != harness.Claude {
			optional = append(optional, h)
		}
	}
	if len(optional) == 0 {
		return nil
	}
	if err := ensureHarnesses(ctx, container, optional, launch); err != nil {
		return err
	}
	syncHarnessAuth(ctx, container, optional)
	return ctx.Err()
}

// ensureHarnesses installs the harnesses missing from container: those enabled
// after its repo was added. If the one being launched is missing, only that one
// is installed: the user is waiting for it, and the rest can wait for a later
// attach.
func ensureHarnesses(ctx context.Context, container string, optional []harness.Harness, launch harness.ID) error {
	missing, err := missingHarnesses(ctx, container, optional)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Carry on: a harness that is present still works, and one that isn't
		// fails at launch with the shell's own "not found".
		fmt.Fprintf(cobraOutErr(), "warn: check installed harnesses: %v\n", err)
		return nil
	}
	if i := slices.IndexFunc(missing, func(h harness.Harness) bool { return h.ID == launch }); i >= 0 {
		return installLaunched(ctx, container, missing[i], slices.Delete(slices.Clone(missing), i, i+1))
	}
	return installSide(ctx, container, missing)
}

// installLaunched installs the harness about to be launched. others are also
// missing but left for later.
func installLaunched(ctx context.Context, container string, h harness.Harness, others []harness.Harness) error {
	switch {
	case len(others) == 0:
		_ = os.Remove(sideInstallMarker(container)) // nothing left that it could hold back
	case !sideInstallsPaused(container):
		fmt.Fprintf(cobraOut(), "→ %s also missing here; a later attach installs the rest\n", harnessNames(others))
	default:
		printPaused(container, others)
	}
	release, missing, err := lockAndRecheck(ctx, container, []harness.Harness{h})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("prepare to install %s: %w", h.Name, err)
	}
	defer release()
	if len(missing) == 0 {
		return nil
	}
	announceInstall(container, h)
	if err := applyHarness(ctx, container, h.ID, cobraOut()); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("install %s: %w", h.Name, err)
	}
	return nil
}

// installSide installs harnesses the user didn't ask to launch. Problems only
// warn, and all of them together get sideInstallTimeout.
func installSide(ctx context.Context, container string, missing []harness.Harness) error {
	if len(missing) == 0 {
		return nil
	}
	if sideInstallsPaused(container) {
		printPaused(container, missing)
		return nil
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, sideInstallTimeout)
	defer cancelWait()
	release, missing, err := lockAndRecheck(waitCtx, container, missing)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprintf(cobraOutErr(), "warn: missing coding agents not installed: %v; the next attach tries again\n", err)
		return nil
	}
	defer release()
	if len(missing) == 0 {
		return nil
	}
	// The session we waited for may have just timed out.
	if sideInstallsPaused(container) {
		printPaused(container, missing)
		return nil
	}

	sideCtx, cancel := context.WithTimeout(ctx, sideInstallTimeout)
	defer cancel()
	for i, h := range missing {
		announceInstall(container, h)
		err := applyHarness(sideCtx, container, h.ID, cobraOut())
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(sideCtx.Err(), context.DeadlineExceeded):
			pauseSideInstalls(container)
			fmt.Fprintf(cobraOutErr(), "warn: %s not installed: the %s ahjo allows for this while you wait ran out.\n"+
				"      Continuing without, and not trying again here for %d hours. To install now, with more time: %s\n",
				harnessNames(missing[i:]), sideInstallTimeout, int(sideInstallPause.Hours()), installCommands(container, missing[i:]))
			return nil
		default:
			fmt.Fprintf(cobraOutErr(), "warn: install %s: %v; continuing without it, the next attach tries again\n", h.Name, err)
		}
	}
	return nil
}

func announceInstall(container string, h harness.Harness) {
	fmt.Fprintf(cobraOut(), "→ %s is missing from this container; installing it now (large download, hundreds of MB on disk).\n  %s\n",
		h.Name, inheritHint(container))
}

func printPaused(container string, missing []harness.Harness) {
	fmt.Fprintf(cobraOut(), "→ %s not installed here: the last try timed out. To install now, with more time: %s\n",
		harnessNames(missing), installCommands(container, missing))
}

// installCommands lists one command per harness: launching one installs only
// that one.
func installCommands(container string, hs []harness.Harness) string {
	alias := aliasForContainer(container)
	var cmds []string
	for _, h := range hs {
		cmds = append(cmds, fmt.Sprintf("`ahjo %s %s`", h.ID, alias))
	}
	return strings.Join(cmds, ", ")
}

// lockAndRecheck takes the install lock, because attaches from two terminals
// would otherwise install over each other, and returns which of hs are still
// missing: the previous holder has usually just installed them.
func lockAndRecheck(ctx context.Context, container string, hs []harness.Harness) (func(), []harness.Harness, error) {
	release, err := lockHarnessInstall(ctx, container, func() {
		fmt.Fprintln(cobraOut(), "→ another ahjo session is installing coding agents in this container; waiting for it")
	})
	if err != nil {
		return nil, nil, err
	}
	missing, err := missingHarnesses(ctx, container, hs)
	if err != nil {
		release()
		return nil, nil, err
	}
	return release, missing, nil
}

// sideInstallTimeout limits installing the harnesses the user didn't ask to
// launch, all together, since they hold up the session they did ask for. Codex
// is a 200 MB download, so 5 minutes is enough for it from about 5.5 Mbit/s up.
// A stalled download gives up sooner, see vendor-install.sh. A launched harness
// gets Apply's own limit.
var sideInstallTimeout = 5 * time.Minute

// sideInstallPause is how long side installs are skipped in a container after
// one timed out. On a slow link every attach would otherwise lose
// sideInstallTimeout again.
const sideInstallPause = 24 * time.Hour

// sideInstallMarker's modification time is when a side install last timed out
// in container. Its age decides, so an old one needs no cleanup.
func sideInstallMarker(container string) string {
	return filepath.Join(harnessInstallDir(), container+".timed-out")
}

func sideInstallsPaused(container string) bool {
	st, err := os.Stat(sideInstallMarker(container))
	if err != nil {
		return false
	}
	age := time.Since(st.ModTime())
	return age >= 0 && age < sideInstallPause // negative: the clock was set back
}

// pauseSideInstalls is best-effort: without the marker the next attach just
// tries again.
func pauseSideInstalls(container string) {
	p := sideInstallMarker(container)
	_ = os.Remove(p) // rewriting an empty file need not update its time
	_ = os.WriteFile(p, nil, 0o600)
}

func harnessInstallDir() string { return filepath.Join(paths.AhjoDir(), "harness-install") }

// aliasForContainer returns an alias to show in a suggested command.
func aliasForContainer(container string) string {
	if reg, err := registry.Load(); err == nil {
		for _, b := range reg.Branches {
			if b.IncusName == container && len(b.Aliases) > 0 {
				return b.Aliases[0]
			}
		}
	}
	return "<alias>"
}

// inheritHint says how to avoid repeating the install in each branch. Branches
// are copied from their repo's default-branch container, not from ahjo-base,
// so `ahjo update` only helps repos added after it.
func inheritHint(container string) string {
	def := "<repo>@<default-branch>"
	if reg, err := registry.Load(); err == nil {
		if repo := repoForContainerIn(reg, container); repo != nil {
			if isRepoBase(repo, container) {
				return "This is the repo's default branch, so new and --update'd branches will inherit it."
			}
			for _, b := range reg.Branches {
				if isRepoBase(repo, b.IncusName) && len(b.Aliases) > 0 {
					def = b.Aliases[0]
				}
			}
		}
	}
	return fmt.Sprintf("To have new and --update'd branches of this repo inherit it, attach once to the default branch: `ahjo shell %s`.", def)
}

// lockHarnessInstall takes the install lock for one container, calling onWait
// once if it has to wait. It is separate from lockfile.Acquire, which a long
// download would block for every other ahjo command.
func lockHarnessInstall(ctx context.Context, container string, onWait func()) (func(), error) {
	dir := harnessInstallDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, container+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for waited := false; ; waited = true {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			// Closing the only descriptor drops the flock. The file stays:
			// deleting it could split waiters across two files.
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			f.Close()
			return nil, fmt.Errorf("flock: %w", err)
		}
		if !waited {
			onWait()
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("waiting for another ahjo session: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// clonedLoginsMarker exists from just before container is cloned until its
// inherited login has been dealt with. A host-side file, so that an ordinary
// attach learns there is nothing to do without an incus call, and a create
// interrupted before its first start is still cleaned up later.
func clonedLoginsMarker(container string) string {
	return filepath.Join(paths.AhjoDir(), "cloned-logins", container)
}

func markClonedLogins(container string) error {
	p := clonedLoginsMarker(container)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600)
}

// scrubClonedLogins removes the login copies a new clone inherited from its
// repo's base container. Otherwise branches created after `ahjo harness
// disable` would still receive them. An enabled harness gets a fresh one
// from syncHarnessAuth. The user's own logins are kept.
func scrubClonedLogins(ctx context.Context, container string) {
	marker := clonedLoginsMarker(container)
	if _, err := os.Stat(marker); err != nil {
		return
	}
	var ids []harness.ID
	for _, h := range harness.All() {
		if _, ok := copiedLogins[h.ID]; ok {
			ids = append(ids, h.ID)
		}
	}
	if _, err := removeCopiedLogins(ctx, container, ids...); err != nil {
		fmt.Fprintf(cobraOutErr(), "warn: could not remove the logins copied from the base container: %v; the next attach tries again\n", err)
		return
	}
	_ = os.Remove(marker)
}

// missingHarnessScript prints each argument that is not a runnable command. No
// login shell on purpose: it must resolve the way Claude's own shells do, i.e.
// through /usr/local/bin rather than ~/.profile's PATH.
const missingHarnessScript = `for b in "$@"; do command -v "$b" >/dev/null 2>&1 || echo "$b"; done`

// missingHarnesses checks all of them in one exec, since it runs on every attach.
func missingHarnesses(ctx context.Context, container string, hs []harness.Harness) ([]harness.Harness, error) {
	ctx, cancel := context.WithTimeout(ctx, harnessExecTimeout)
	defer cancel()
	argv := []string{"bash", "-c", missingHarnessScript, "ahjo-check"}
	for _, h := range hs {
		argv = append(argv, h.Binary)
	}
	out, err := incus.ExecInputContext(ctx, container, 1000, nil, nil, argv...)
	if err != nil {
		return nil, err
	}
	absent := map[string]bool{}
	for _, b := range strings.Fields(string(out)) {
		absent[b] = true
	}
	var missing []harness.Harness
	for _, h := range hs {
		if absent[h.Binary] {
			missing = append(missing, h)
		}
	}
	return missing, nil
}

// syncHarnessAuth passes the host login of each harness into container. API
// keys are not handled here: branchEnv forwards those per session.
// Problems only warn: the session is useful without them.
//
// A repo's default-branch container is also the base its branches are cloned
// from, so a login written here is copied along; scrubClonedLogins removes it.
func syncHarnessAuth(ctx context.Context, container string, optional []harness.Harness) {
	for _, h := range optional {
		var warning string
		var err error
		switch h.ID {
		case harness.Codex:
			warning, err = syncCodexAuth(ctx, container)
		case harness.Agy:
			err = syncAgyLogin(ctx, container)
		}
		if ctx.Err() != nil {
			return
		}
		if warning != "" {
			fmt.Fprintf(cobraOutErr(), "warn: %s login: %s\n", h.Name, warning)
		}
		if err != nil {
			fmt.Fprintf(cobraOutErr(), "warn: %s login not passed to the container: %v\n", h.Name, err)
		}
	}
}

func syncCodexAuth(ctx context.Context, container string) (warning string, err error) {
	auth, warning, err := codexContainerAuth(ctx)
	if err != nil {
		if ctx.Err() == nil {
			// Still seed config.toml: the user may log in inside the container.
			_ = writeCodexAuth(ctx, container, nil)
		}
		return warning, err
	}
	return warning, writeCodexAuth(ctx, container, auth)
}

// Exit codes of the scripts that write a login. Their stderr is discarded so
// that no tool can echo part of a login, which leaves these to tell the user
// what happened.
const (
	authSymlink    = 10
	authUnreadable = 11
	authNoJQ       = 12
	authTruncated  = 13
)

// authScriptError words a failed login script. links and files name what the
// script refuses to follow or can't read.
func authScriptError(err error, links, files string) error {
	var ee *incus.ExecError
	if errors.As(err, &ee) {
		switch ee.Code {
		case authSymlink:
			return errors.New(links + " is a symlink in the container; leaving it alone")
		case authUnreadable:
			return errors.New(files + " in the container is not a readable file; leaving it alone")
		case authNoJQ:
			return errors.New("jq is missing in the container, so an existing login can't be checked")
		case authTruncated:
			return errors.New("the login did not arrive intact; the existing file was kept")
		}
	}
	return err
}

// codexAuthScript installs the auth.json arriving on stdin as
// $HOME/.codex/auth.json. It runs as the container user, so it can't be tricked
// into touching anything that user couldn't already.
//
//   - ahjo's own copy is replaced: refresh_token exactly "" and no API key, the
//     same test as removeCopiedCodexLoginScript. So is a file that holds no
//     login: empty, invalid JSON, null, or an object with nothing filled in
//     besides auth_mode and last_refresh. Left alone, that would keep Codex
//     logged out without explanation. Any other valid JSON is treated as the
//     user's, whatever its shape.
//   - A symlinked .codex or auth.json is refused rather than followed: the user
//     put it there, and its target may be shared.
//   - The input is validated before the rename. If ahjo dies mid-stream the
//     script just sees EOF, and must not install half a file.
//
// $1 is ahjoharnesses.CodexConfigScript, run here to save an exec: a codex that
// a repo Feature or npm installed never went through ahjo's installer. With $2
// set to "config-only" nothing else happens.
const codexAuthScript = `set -eu
umask 077
dir="${HOME:?}/.codex"
dst="$dir/auth.json"
if [ -L "$dir" ]; then exit 10; fi
# Best-effort, and away from stdin, which carries the login.
bash -c "$1" </dev/null >/dev/null 2>&1 || true
if [ "$2" = config-only ]; then exit 0; fi
if [ -L "$dst" ]; then exit 10; fi
command -v jq >/dev/null || exit 12
if [ -e "$dst" ]; then
	if [ ! -f "$dst" ] || [ ! -r "$dst" ]; then exit 11; fi
	if [ -s "$dst" ] && jq empty "$dst" >/dev/null 2>&1 &&
		! jq -e '
			. == null or (type == "object" and (
				([del(.auth_mode, .last_refresh) | .. | scalars | select(. != null and . != "")] == [])
				or (.tokens.refresh_token == "" and ((.OPENAI_API_KEY // "") == ""))
			))
		' "$dst" >/dev/null 2>&1; then
		echo kept
		exit 0
	fi
fi
mkdir -p "$dir"
tmp="$(mktemp "$dir/.auth.json.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
cat >"$tmp"
jq -e 'type == "object"' "$tmp" >/dev/null 2>&1 || exit 13
mv -fT "$tmp" "$dst"
echo written
`

// writeCodexAuth streams auth into container and seeds config.toml if missing;
// nil auth means only the latter. The login travels on stdin only, never
// through argv, env or a host file.
func writeCodexAuth(ctx context.Context, container string, auth []byte) error {
	ctx, cancel := context.WithTimeout(ctx, harnessExecTimeout)
	defer cancel()
	mode := "login"
	if auth == nil {
		mode = "config-only"
	}
	_, err := incus.ExecInputContext(ctx, container, 1000,
		map[string]string{"HOME": "/home/ubuntu"}, auth,
		"sh", "-c", codexAuthScript, "ahjo-codex-auth", ahjoharnesses.CodexConfigScript, mode)
	return authScriptError(err, "~/.codex or ~/.codex/auth.json", "~/.codex/auth.json")
}
