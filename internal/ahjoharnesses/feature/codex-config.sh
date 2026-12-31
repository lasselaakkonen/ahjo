#!/bin/bash
# Seeds ~/.codex/config.toml, as the remote user. These defaults matter when
# Claude calls `codex` itself, without ahjo's launch flags. The container is the
# security boundary, so Codex's own sandbox and approval prompts are off.
#
# An existing file, or a symlink to one, belongs to the user: leave it alone.
set -euo pipefail

: "${HOME:?}"
cfg="$HOME/.codex/config.toml"
if [ -e "$cfg" ] || [ -L "$cfg" ]; then
    exit 0
fi
mkdir -p "$HOME/.codex"
cat > "$cfg" <<'TOML'
cli_auth_credentials_store = "file"
approval_policy = "never"
sandbox_mode = "danger-full-access"

[projects."/repo"]
trust_level = "trusted"
TOML
