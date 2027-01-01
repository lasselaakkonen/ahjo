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

# install_vendor <id> <binary>: runs the official installer unless the user
# already installed the agent there and only the link is missing, which saves a
# large download. Then links it: `incus exec` and Claude's shells don't source
# ~/.profile, and following the installer's path keeps self-updates working.
install_vendor() {
    local id="$1" bin="$2"
    # The script goes in as an argument because the user can't enter the
    # root-owned Feature dir.
    if ! as_user test -x "$bin"; then
        as_user bash -lc "$(cat "$here/vendor-install.sh")" vendor-install "$id"
    fi
    if ! as_user test -x "$bin"; then
        echo "ahjo-harnesses: $id installer did not produce $bin" >&2
        exit 1
    fi
    ln -sfn "$bin" "/usr/local/bin/$id"
}

install_codex() {
    install_vendor codex "$_REMOTE_USER_HOME/.local/bin/codex"
    # Fed on stdin so the user needs no access to the root-owned Feature dir.
    as_user bash -s < "$here/codex-config.sh"
}

install_agy() {
    install_vendor agy "$_REMOTE_USER_HOME/.local/bin/agy"
    as_user bash -s < "$here/agy-config.sh"
}

install_opencode() {
    install_vendor opencode "$_REMOTE_USER_HOME/.opencode/bin/opencode"
}

for id in ${HARNESSES//,/ }; do
    case "$id" in
        claude) ;;
        codex) install_codex ;;
        agy) install_agy ;;
        opencode) install_opencode ;;
        *)
            echo "ahjo-harnesses: no installer for harness '$id'" >&2
            exit 1
            ;;
    esac
done
