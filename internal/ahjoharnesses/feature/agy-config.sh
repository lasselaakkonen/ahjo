#!/bin/bash
# Seeds ~/.gemini/antigravity-cli/settings.json, as the remote user, so agy
# doesn't ask whether to trust /repo. It asks even with
# --dangerously-skip-permissions.
#
# An existing file, or a symlink to one, belongs to the user: leave it alone.
# The first-run wizard is not skipped here: it asks for consent to Google's
# terms, which is the user's to give.
set -euo pipefail

: "${HOME:?}"
umask 077
cfg="$HOME/.gemini/antigravity-cli/settings.json"
if [ -e "$cfg" ] || [ -L "$cfg" ]; then
    exit 0
fi
mkdir -p "$(dirname "$cfg")"
printf '{\n  "trustedWorkspaces": ["/repo"]\n}\n' > "$cfg"
