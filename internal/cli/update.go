package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/lasselaakkonen/ahjo/internal/devcontainer"
	"github.com/lasselaakkonen/ahjo/internal/initflow"
)

// newUpdateCmd is the in-VM half of `ahjo update`. The macOS shim handles its
// own work (resolve the matching ahjo-linux-<arch>, push it into the VM at
// /usr/local/bin/ahjo) and then relays here so this side refreshes everything
// downstream of the host binary: the coding agents on the VM, and the ahjo-base
// image (which bakes claude prep, sshd, and Node into containers).
func newUpdateCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Refresh the in-VM stack: coding agents, ahjo-base image (devcontainer Feature pipeline)",
		Long: `update brings every layer downstream of the host ahjo binary up to date:

  - re-applies the incusbr0 firewall (ahjo-egress ACL, default egress
    reject, eth0 port isolation) so [network] allow_cidrs changes and new
    host addresses take effect; skipped when already current
  - re-runs Anthropic's claude installer on the VM (idempotent — pulls latest)
  - re-runs the installers of the other enabled coding agents ('ahjo harness
    list'); a failure there only warns
  - rebuilds the ahjo-base image by force-replaying the devcontainer
    Feature pipeline (curated upstream Features + ahjo's embedded
    Features) and the enabled coding agents on top of
    images:ubuntu/24.04 (the local ahjo-osbase mirror of upstream is
    reused — re-pulling it would slow update for no gain)

It does not touch worktrees, registry entries, or host claude credentials,
and it does not recreate containers (the firewall step changes the shared
incusbr0 network and default profile; the firewall is expected to apply to
running containers right away, and the first time Incus may re-attach their
network interfaces and drop open connections, so run update when no container
is mid-task). The new image is used by repos added after the update. Branch
containers are cloned from their repo's own base container, also with
--update, so an existing repo keeps its image until you remove it and add it
again.

On macOS, the host-side 'ahjo update' first pushes the new ahjo-linux-<arch>
binary into the VM and then relays this command, so a single 'ahjo update'
on the Mac drives the whole chain.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !insideLinuxVM() {
				return fmt.Errorf("the in-VM phase of `ahjo update` only runs on Linux; on macOS the same `ahjo update` first pushes the new binary into the VM and then relays this command")
			}
			r := initflow.Runner{Yes: yes, In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
			return r.Execute(vmUpdateSteps(cmd.Context()))
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the per-step confirmation prompt")
	return cmd
}

func vmUpdateSteps(ctx context.Context) []initflow.Step {
	return []initflow.Step{
		subuidGrantStep(),
		limaDNSStep(),
		inotifySysctlStep(),
		networkHardeningStep(),
		{
			Title: "Refresh Claude Code on the VM (idempotent)",
			Note:  "re-runs Anthropic's installer; it's a no-op if already current. Note: Anthropic's installer also auto-updates in the background, so this is mainly belt-and-suspenders.",
			Show:  "bash -lc 'curl -fsSL https://claude.ai/install.sh | bash'",
			Action: func(out io.Writer) error {
				if err := initflow.RunShell(out, "", "bash", "-lc", "curl -fsSL https://claude.ai/install.sh | bash"); err != nil {
					return fmt.Errorf("install.sh: %w", err)
				}
				return nil
			},
		},
		newHarnessSetup(ctx).updateStep(),
		{
			Title: "Rebuild ahjo-base via the devcontainer Feature pipeline",
			Note: "applies the curated upstream Features (common-utils, git, github-cli) " +
				"followed by ahjo's embedded ahjo-default-dev-tools (rg, fd, eza, yq, " +
				"ast-grep, httpie, make) and ahjo-runtime (sshd, ahjo-claude-prepare, " +
				"claude), plus the other enabled coding agents, to a fresh transient container off " + devcontainer.OSBaseAlias + ", " +
				"then publishes the result as ahjo-base. The local " + devcontainer.OSBaseAlias + " " +
				"mirror of " + devcontainer.UpstreamRemote + " is reused — re-pulling it would " +
				"slow update for no gain.",
			Show: "delete incus image alias '" + devcontainer.AhjoBaseAlias + "' (if present)\n" +
				"incus launch " + devcontainer.OSBaseAlias + " ahjo-build-<rand>\n" +
				"apply ghcr.io/devcontainers/features/{common-utils,git,github-cli}\n" +
				"apply embedded ahjo-default-dev-tools + ahjo-runtime\n" +
				"install the other enabled coding agents\n" +
				"incus publish ahjo-build-<rand> --alias " + devcontainer.AhjoBaseAlias + "\n" +
				"incus delete ahjo-build-<rand>",
			Action: func(out io.Writer) error {
				return devcontainer.BuildAhjoBase(ctx, out, true)
			},
			Post: "\nDone. Repos you add from now on use the new image. Existing repos keep theirs:\n" +
				"their branches are cloned from the repo's own base container.",
		},
	}
}
