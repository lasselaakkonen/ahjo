// Package ahjoharnesses embeds the ahjo-harnesses devcontainer Feature, which
// installs the optional coding agents (every harness except claude, which
// ahjo-runtime installs). The same script runs at two moments: while baking
// ahjo-base, and on attach in containers that predate the harness being
// enabled. See devcontainer.ApplyHarness.
package ahjoharnesses

import (
	"embed"

	"github.com/lasselaakkonen/ahjo/internal/featurefs"
)

//go:embed all:feature
var FeatureFS embed.FS

const FeatureID = "ahjo-harnesses"

// OptionHarnesses is the Feature option (an env var for install.sh) holding
// the comma-separated harness IDs to install.
const OptionHarnesses = "HARNESSES"

// CodexConfigScript seeds ~/.codex/config.toml when run with bash as the
// container user. install.sh runs it too; the attach path needs it for a codex
// that something other than ahjo installed.
//
//go:embed feature/codex-config.sh
var CodexConfigScript string

// AgyConfigScript is the same for agy's settings.json.
//
//go:embed feature/agy-config.sh
var AgyConfigScript string

// Materialize copies the embedded feature dir into dst. Mode handling (exec
// bit on *.sh) is shared with every built-in Feature via featurefs.Materialize.
func Materialize(dst string) error {
	return featurefs.Materialize(FeatureFS, dst)
}
