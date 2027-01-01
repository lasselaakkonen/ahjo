#!/bin/bash
# Runs a coding agent's official installer, as the remote user.
# Usage: vendor-install.sh <codex|agy|opencode>
#
# The installers' own large downloads have little or no stall protection, and
# they can run while someone waits to attach. Their curl calls can't be given
# flags, so the limits go in a curlrc that also applies to them:
#   - give up on a connection below 10 KB/s for 30s, however long the total
#   - retry, which also covers DNS not being up yet right after boot
#   - start no new retry after 2 minutes, so a dead network fails in ~2.5
set -euo pipefail

: "${HOME:?}"
case "${1:-}" in
    codex) url=https://chatgpt.com/codex/install.sh run=(env CODEX_NON_INTERACTIVE=1 sh) args=() ;;
    agy) url=https://antigravity.google/cli/install.sh run=(bash) args=() ;;
    # It takes a version from $VERSION, a name too common to trust. The caller
    # links the binary into /usr/local/bin, so shell profiles stay untouched.
    opencode) url=https://opencode.ai/install run=(env -u VERSION bash) args=(--no-modify-path) ;;
    *)
        echo "vendor-install: unknown agent '${1:-}'" >&2
        exit 1
        ;;
esac
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# CURL_HOME replaces ~/.curlrc, which may hold a proxy the user needs.
cat "$HOME/.curlrc" > "$tmp/.curlrc" 2>/dev/null || true
cat >> "$tmp/.curlrc" <<'CURLRC'

connect-timeout = 10
speed-limit = 10240
speed-time = 30
retry = 4
retry-connrefused
retry-max-time = 120
CURLRC
export CURL_HOME="$tmp"

# To a file, not `| sh`: a retry after a partial response would feed the
# beginning of the script to sh twice, and a cut-off one would run in part.
curl --proto "=https" --tlsv1.2 -fsSL "$url" -o "$tmp/install.sh"
"${run[@]}" "$tmp/install.sh" "${args[@]}" </dev/null
