#!/bin/bash
# Runs OpenAI's Codex installer, as the remote user.
#
# The installer's own large download has no stall protection, and it can run
# while someone waits to attach. Its curl calls can't be given flags, so the
# limits go in a curlrc that also applies to them:
#   - give up on a connection below 10 KB/s for 30s, however long the total
#   - retry, which also covers DNS not being up yet right after boot
#   - start no new retry after 2 minutes, so a dead network fails in ~2.5
set -euo pipefail

: "${HOME:?}"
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
curl --proto "=https" --tlsv1.2 -fsSL https://chatgpt.com/codex/install.sh -o "$tmp/install.sh"
CODEX_NON_INTERACTIVE=1 sh "$tmp/install.sh"
