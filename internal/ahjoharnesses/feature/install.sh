#!/bin/bash
# ahjo-harnesses devcontainer Feature: installs the optional coding agents
# named in $HARNESSES (comma-separated IDs, e.g. "codex"). Runs as root, both
# while baking ahjo-base and on attach in containers missing an enabled
# harness, so every step must be safe to repeat.
#
# claude is deliberately not handled: ahjo-runtime installs it.
#
# No login is ever written here. This script's result is published as an image.
set -euo pipefail

: "${_REMOTE_USER:?ahjo-harnesses: _REMOTE_USER must be set by the runner}"
: "${_REMOTE_USER_HOME:?ahjo-harnesses: _REMOTE_USER_HOME must be set by the runner}"
: "${HARNESSES:=}"

here="$(cd "$(dirname "$0")" && pwd)"

# The runner gives install.sh a root-shaped HOME/USER; installers must see the
# remote user's. They also start in the user's home: codex's installer fails in
# a cwd its user can't enter.
as_user() {
    runuser -u "$_REMOTE_USER" -- env -C "$_REMOTE_USER_HOME" \
        HOME="$_REMOTE_USER_HOME" USER="$_REMOTE_USER" LOGNAME="$_REMOTE_USER" "$@"
}

install_codex() {
    local bin="$_REMOTE_USER_HOME/.local/bin/codex"
    # Skip the large download when the user already installed it themselves and
    # only the link is missing.
    if ! as_user test -x "$bin"; then
        as_user bash -lc "$(cat "$here/codex-install.sh")"
    fi
    if ! as_user test -x "$bin"; then
        echo "ahjo-harnesses: codex installer did not produce $bin" >&2
        exit 1
    fi
    # Same reason as claude: `incus exec` and Claude's shells don't source
    # ~/.profile, and following the installer's path keeps self-updates working.
    ln -sfn "$bin" /usr/local/bin/codex
    # Fed on stdin so the user needs no access to the root-owned Feature dir.
    as_user bash -s < "$here/codex-config.sh"
}

for id in ${HARNESSES//,/ }; do
    case "$id" in
        claude) ;;
        codex) install_codex ;;
        *)
            echo "ahjo-harnesses: no installer for harness '$id'" >&2
            exit 1
            ;;
    esac
done
