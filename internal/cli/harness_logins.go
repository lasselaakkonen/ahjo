package cli

import (
	"context"
	"errors"
	"strings"

	"github.com/lasselaakkonen/ahjo/internal/ahjoharnesses"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
)

// copiedLogin describes the login files ahjo writes into containers for one
// harness, for the code that removes them again.
type copiedLogin struct {
	path         string // $1 of removeScript
	removeScript string // prints one word: removed, absent, kept or nojq
	lifetime     string // what `ahjo harness disable` says about copies
}

var copiedLogins = map[harness.ID]copiedLogin{
	harness.Codex: {
		path:         "/home/ubuntu/.codex/auth.json",
		removeScript: removeCopiedCodexLoginScript,
		lifetime:     "Copied logins expire within 10 days. Deleting a copy doesn't revoke it before that.",
	},
	harness.Agy: {
		path:         "/home/ubuntu/.gemini/antigravity-cli",
		removeScript: removeCopiedAgyLoginScript,
		lifetime: "Copied logins don't expire. Each one, and anything code in a container copied from it, keeps working\n" +
			"until you revoke Antigravity's access in your Google account: https://myaccount.google.com/connections\n" +
			"Deleting a copy doesn't revoke it. Revoking also logs out this host.",
	},
}

// removeCopiedCodexLoginScript deletes the auth.json at $1 only if it is a copy
// ahjo made: refresh_token is exactly "" and there is no API key. A missing or
// null refresh_token is not the same: an API-key login has no tokens at all,
// and is the user's own. ahjo never writes through a symlink, so whatever is
// behind one isn't its copy either. Prints one word, never file contents, and
// drops jq's errors because they can quote them.
const removeCopiedCodexLoginScript = `
if [ -L "$1" ] || [ -L "$(dirname "$1")" ]; then echo kept
elif [ ! -e "$1" ]; then echo absent
elif ! command -v jq >/dev/null 2>&1; then echo nojq
elif jq -e '.tokens.refresh_token == "" and ((.OPENAI_API_KEY // "") == "")' "$1" >/dev/null 2>&1; then
	rm -f -- "$1" && echo removed
else echo kept
fi`

// removeEachScript runs the script/path pairs in its arguments.
const removeEachScript = `while [ "$#" -gt 1 ]; do sh -c "$1" sh "$2" || exit 1; shift 2; done`

// removeCopiedLogins deletes the logins of the given harnesses that ahjo copied
// into a running container, in one exec, and reports whether there was one. The
// user's own logins are kept.
func removeCopiedLogins(ctx context.Context, container string, ids ...harness.ID) (removed bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, harnessExecTimeout)
	defer cancel()
	argv := []string{"sh", "-c", removeEachScript, "sh"}
	for _, id := range ids {
		argv = append(argv, copiedLogins[id].removeScript, copiedLogins[id].path)
	}
	// As ubuntu, not root: the paths are under directories container code controls.
	out, err := incus.ExecInputContext(ctx, container, 1000, nil, nil, argv...)
	if err != nil {
		return false, err
	}
	words := strings.Fields(string(out))
	if len(words) == 0 {
		return false, errors.New("unexpected answer from the container")
	}
	for _, w := range words {
		switch w {
		case "removed":
			removed = true
		case "absent", "kept":
		case "nojq":
			err = errors.New("jq is not installed, so ahjo can't tell whose login it is")
		default:
			return removed, errors.New("unexpected answer from the container")
		}
	}
	return removed, err
}

// agyLoginLib is shared by the scripts that write and remove agy's login, so
// they can't disagree on whose a file is. It expects $dir.
//
// Whose login is it? A copy ahjo made looks exactly like one the user made, and
// agy rewrites its files whenever it refreshes the access token. What stays the
// same is the refresh token: Google doesn't rotate it, and every login gets a
// new one. So ahjo records the SHA-256 of each refresh token it delivers in
// $mark, before delivering it. A file whose token is on the list came from
// ahjo, however often agy has rewritten it; any other login is the user's.
//
// The list only grows. An agy still running with an earlier copy can write that
// login back after ahjo has replaced or removed it, and it must still be
// recognised then. The hashes are no secret: a random token can't be recovered
// from its hash. Code in the container could edit the list, but gains nothing
// beyond having its own files deleted.
//
// kind prints: absent, empty (no login in it), copy or own. Anything valid but
// unfamiliar is own. The session file is opaque and belongs to the unified one.
const agyLoginLib = `
plain="$dir/antigravity-oauth-token"
unified="$plain-unified"
session="$unified-session"
mark="$dir/.ahjo-copied-logins"
token_hash() { jq -j .token.refresh_token "$1" 2>/dev/null | sha256sum | cut -d" " -f1; }
kind() {
	if [ ! -e "$1" ]; then echo absent
	elif jq -e '(.token.refresh_token | type) == "string" and .token.refresh_token != ""' "$1" >/dev/null 2>&1; then
		if [ -f "$mark" ] && grep -qxF -e "$(token_hash "$1")" "$mark" 2>/dev/null; then echo copy; else echo own; fi
	elif [ -r "$1" ] && { [ ! -s "$1" ] || ! jq empty "$1" >/dev/null 2>&1 || jq -e '
			. == null or (type == "object" and
				([del(.auth_method, .unified, .id_token_email, .token.token_type, .token.expiry)
					| .. | scalars | select(. != null and . != "")] == []))
		' "$1" >/dev/null 2>&1; }; then echo empty
	else echo own
	fi
}
linked() {
	for f in "$(dirname "$dir")" "$dir" "$plain" "$unified" "$session" "$mark"; do
		if [ -L "$f" ]; then return 0; fi
	done
	return 1
}
`

// removeCopiedAgyLoginScript deletes what ahjo put in $1, and nothing else.
const removeCopiedAgyLoginScript = `dir="$1"` + agyLoginLib + `
if linked; then echo kept; exit 0; fi
if [ ! -e "$plain" ] && [ ! -e "$unified" ]; then echo absent; exit 0; fi
if ! command -v jq >/dev/null 2>&1 || ! command -v sha256sum >/dev/null 2>&1; then echo nojq; exit 0; fi
p="$(kind "$plain")"
u="$(kind "$unified")"
if [ "$p" != copy ] && [ "$u" != copy ]; then echo kept; exit 0; fi
if [ "$p" = copy ]; then rm -f -- "$plain" || exit 1; fi
if [ "$u" = copy ]; then rm -f -- "$unified" "$session" || exit 1; fi
echo removed
`

// agyAuthScript installs the login arriving on stdin as agy's plain token
// file, the only one that works on its own both with and without D-Bus. It runs
// as the container user, like codexAuthScript, and shares its exit codes.
//
//   - If the user logged in here themselves, that login stays, and only ahjo's
//     copies are removed, so agy can't end up switching between two accounts.
//   - Otherwise unified and session, which agy writes when it refreshes, are
//     deleted before the new login arrives: they may belong to another account.
//     When they are a matching pair for this very login, nothing needs doing.
//     Unified without a session, or with one from another time, doesn't count:
//     agy may fail on it without D-Bus.
//
// $1 is ahjoharnesses.AgyConfigScript. $2 is "login", or "config-only" to skip
// the login. $3 is the host's completed onboarding.json or empty; it is only
// written where the wizard has not been completed.
const agyAuthScript = `set -eu
umask 077
dir="${HOME:?}/.gemini/antigravity-cli"` + agyLoginLib + `
if [ -L "$HOME/.gemini" ] || [ -L "$dir" ]; then exit 10; fi
# Both best-effort, and away from stdin, which carries the login.
bash -c "$1" </dev/null >/dev/null 2>&1 || true
seed_onboarding() {
	cache="$dir/cache"
	file="$cache/onboarding.json"
	if [ -L "$cache" ] || [ -L "$file" ] || ! command -v jq; then return 0; fi
	if jq -e '.onboardingComplete == true' "$file"; then return 0; fi
	mkdir -p "$cache" && new="$(mktemp "$cache/.onboarding.json.XXXXXX")" || return 0
	{ jq --argjson done "$1" 'objects + $done' "$file" >"$new" && [ -s "$new" ]; } || printf '%s\n' "$1" >"$new"
	mv -fT "$new" "$file" || rm -f "$new"
}
if [ -n "$3" ]; then seed_onboarding "$3" </dev/null >/dev/null 2>&1 || true; fi
if [ "$2" = config-only ]; then exit 0; fi
if linked; then exit 10; fi
if ! command -v jq >/dev/null || ! command -v sha256sum >/dev/null; then exit 12; fi
for f in "$plain" "$unified" "$session" "$mark"; do
	if [ -e "$f" ] && { [ ! -f "$f" ] || [ ! -r "$f" ]; }; then exit 11; fi
done
p="$(kind "$plain")"
u="$(kind "$unified")"
if [ "$p" = own ] || [ "$u" = own ]; then
	if [ "$p" = copy ]; then rm -f "$plain"; fi
	if [ "$u" = copy ]; then rm -f "$unified" "$session"; fi
	echo kept
	exit 0
fi
mkdir -p "$dir"
tmp="$(mktemp "$dir/.antigravity-oauth-token.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
cat >"$tmp"
jq -e '(.token.refresh_token | type) == "string" and .token.refresh_token != ""' "$tmp" >/dev/null 2>&1 || exit 13
hash="$(token_hash "$tmp")"
if [ "$p$u" = copycopy ] && [ -s "$session" ] &&
	[ "$(token_hash "$plain")" = "$hash" ] && [ "$(token_hash "$unified")" = "$hash" ]; then
	apart=$(($(stat -c %Y "$unified") - $(stat -c %Y "$session")))
	if [ "$apart" -ge -10 ] && [ "$apart" -le 10 ]; then
		echo current
		exit 0
	fi
fi
grep -qxF -e "$hash" "$mark" 2>/dev/null || printf '%s\n' "$hash" >>"$mark"
rm -f "$unified" "$session"
mv -fT "$tmp" "$plain"
echo written
`

func syncAgyLogin(ctx context.Context, container string) error {
	login, err := agyContainerLogin()
	if err != nil {
		// Still seed the settings: the user may log in inside the container.
		_ = writeAgyLogin(ctx, container, nil, harness.AgyOnboarding())
		return err
	}
	return writeAgyLogin(ctx, container, login, harness.AgyOnboarding())
}

// writeAgyLogin is writeCodexAuth for agy: the login travels on stdin only.
// onboarding holds no secret.
func writeAgyLogin(ctx context.Context, container string, login []byte, onboarding string) error {
	ctx, cancel := context.WithTimeout(ctx, harnessExecTimeout)
	defer cancel()
	mode := "login"
	if login == nil {
		mode = "config-only"
	}
	_, err := incus.ExecInputContext(ctx, container, 1000,
		map[string]string{"HOME": "/home/ubuntu"}, login,
		"sh", "-c", agyAuthScript, "ahjo-agy-auth", ahjoharnesses.AgyConfigScript, mode, onboarding)
	return authScriptError(err, "~/.gemini, or a login file under it,", "a login file in ~/.gemini/antigravity-cli")
}
