package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/spf13/cobra"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
	"github.com/lasselaakkonen/ahjo/internal/paths"
)

func newCodexCmd() *cobra.Command {
	return newHarnessLaunchCmd(harness.Codex, "OpenAI Codex",
		`Codex is installed into the container if it is missing, and the host's Codex
login is passed in without its refresh token. A login made inside the container
is left alone.`)
}

func newAgyCmd() *cobra.Command {
	return newHarnessLaunchCmd(harness.Agy, "the Google Antigravity CLI",
		`agy is installed into the container if it is missing, and the host's Google
login is copied in. That copy keeps working until you revoke it in your Google
account. A login made inside the container is left alone.`)
}

func newOpencodeCmd() *cobra.Command {
	return newHarnessLaunchCmd(harness.Opencode, "OpenCode",
		`opencode is installed into the container if it is missing. The provider API
keys saved with `+"`ahjo harness login opencode`"+` are forwarded as environment
variables, as they are in every ahjo session while OpenCode is enabled.`)
}

// newHarnessLaunchCmd builds `ahjo <id> <alias>` for a harness besides Claude.
func newHarnessLaunchCmd(id harness.ID, product, about string) *cobra.Command {
	h, _ := harness.Get(id)
	var update bool
	var force bool
	var containerConfig string
	cmd := &cobra.Command{
		Use:   string(id) + " <alias>",
		Short: "Start (if needed) and launch `" + h.Binary + "` inside the branch's container",
		Long: `Like ` + "`ahjo claude`" + `, but launches ` + product + ` in /repo as the
in-container ` + "`ubuntu`" + ` user. Requires ` + "`ahjo harness enable " + string(id) + "`" + ` first.

` + about + `

--update and --force work as in ` + "`ahjo claude`" + `.

` + containerConfigHelpBlock,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHarness(cmd.Context(), id, args[0], update, force, containerConfig)
		},
	}
	cmd.Flags().BoolVar(&update, "update", false, updateFlagUsage)
	cmd.Flags().BoolVar(&force, "force", false, forceFlagUsage)
	cmd.Flags().StringVar(&containerConfig, "container-config", "", containerConfigFlagShort)
	return cmd
}

// runHarness prepares alias's container and runs harness id in it, attached to
// the user's terminal, exiting with its exit code.
func runHarness(ctx context.Context, id harness.ID, alias string, update, force bool, containerConfig string) error {
	h, enabled, err := launchableHarness(id, cobraOutErr())
	if err != nil {
		return err
	}
	br, containerName, err := prepareBranchContainer(ctx, alias, update, force, containerConfig, enabled, id)
	if err != nil {
		return err
	}
	dcConf, err := loadDevcontainerSafe(containerName)
	if err != nil {
		return err
	}
	env, skip, err := branchEnv(containerName, dcConf)
	if err != nil {
		fmt.Fprintf(cobraOutErr(), "warn: collect forward env: %v\n", err)
	}
	skip.report(cobraOutErr())
	if id == harness.Opencode {
		fmt.Fprint(cobraOutErr(), opencodeKeyWarning(env))
	}
	if err := runPostAttach(ctx, containerName, dcConf, env); err != nil {
		return err
	}
	// Refresh the ahjo-state snapshots so this session's first on-demand read
	// (per AHJO.md) and the statusline's first tick reflect current bridge state.
	refreshAhjoState(alias)
	recordLastHarness(id)
	// Launch through `bash -lc 'exec …'` so ~/.profile fires and ~/.local/bin
	// lands on PATH — otherwise claude's self-check ("native install exists but
	// ~/.local/bin not in PATH") prints on every start. `exec` replaces bash
	// with the harness so signals + exit codes still pass through unchanged.
	code, err := incus.ExecAttachWait(containerName, 1000, env, paths.RepoMountPath,
		"bash", "-lc", h.LaunchScript())
	showPostAttachStatus(br, containerName)
	if err != nil {
		return err
	}
	if code != 0 {
		os.Exit(code)
	}
	return nil
}

// launchableHarness checks that id may be launched, before any container is
// touched, and returns it with the full enabled set.
func launchableHarness(id harness.ID, warn io.Writer) (harness.Harness, []harness.Harness, error) {
	enabled, err := loadEnabledHarnesses(warn)
	for _, h := range enabled {
		if h.ID == id {
			// Claude needs no config, so it launches even when config.toml is
			// broken; branchEnv reports that error.
			return h, enabled, nil
		}
	}
	if err != nil {
		return harness.Harness{}, nil, err
	}
	name := string(id)
	if h, ok := harness.Get(id); ok {
		name = h.Name
	}
	return harness.Harness{}, nil, fmt.Errorf("%s is not enabled; run `ahjo harness enable %s` first", name, id)
}

// unknownHarnessWarning keeps the warning to one per process.
var unknownHarnessWarning sync.Once

// loadEnabledHarnesses resolves config.toml's harness list, warning about names
// this binary doesn't know. On a config error it still returns the Claude-only
// default alongside the error.
func loadEnabledHarnesses(warn io.Writer) ([]harness.Harness, error) {
	cfg, err := config.Load()
	if err != nil {
		enabled, _ := harness.Resolve(nil)
		return enabled, err
	}
	enabled, unknown := harness.Resolve(cfg.Harnesses)
	if len(unknown) > 0 {
		unknownHarnessWarning.Do(func() {
			fmt.Fprintf(warn, "warn: ignoring unknown harnesses in %s: %q\n", paths.ConfigPath(), unknown)
		})
	}
	return enabled, nil
}

// recordLastHarness remembers id for `ahjo top`'s picker. Best-effort: it's
// only a cursor position, not worth a warning. Written via rename so a
// concurrent reader never sees a partial ID.
func recordLastHarness(id harness.ID) {
	tmp, err := os.CreateTemp(paths.AhjoDir(), "last-harness-*.tmp")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.WriteString(string(id) + "\n")
	if cerr := tmp.Close(); werr != nil || cerr != nil {
		return
	}
	_ = os.Rename(tmp.Name(), paths.LastHarnessPath())
}
