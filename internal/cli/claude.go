package cli

import (
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/lasselaakkonen/ahjo/internal/harness"
)

func newClaudeCmd() *cobra.Command {
	var update bool
	var force bool
	var containerConfig string
	cmd := &cobra.Command{
		Use:   "claude <alias>",
		Short: "Start (if needed) and launch `claude` inside the branch's container",
		Long: `Start the container if needed, wire SSH proxy + sshd, then ` +
			"`incus exec --force-interactive`" + ` directly into ` + "`claude`" + ` as the
in-container ` + "`ubuntu`" + ` user in /repo. Use ` + "`ahjo shell`" + ` for an interactive
shell instead.

Pass --update to discard the existing container before attaching: ahjo stops
it, deletes it, and recreates it from the repo's default-branch container.
The default branch itself can't be recreated this way, not even with --force:
its container is the one the others are copied from.

Before recreating with --update, ahjo inspects /repo for uncommitted/unpushed
work (starting a stopped container for the check, after prompting). If /repo
is dirty — or the user declines the start prompt — the command refuses to
proceed; pass --force to skip the check and recreate anyway.

` + containerConfigHelpBlock,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHarness(cmd.Context(), harness.Claude, args[0], update, force, containerConfig)
		},
	}
	cmd.Flags().BoolVar(&update, "update", false, updateFlagUsage)
	cmd.Flags().BoolVar(&force, "force", false, forceFlagUsage)
	cmd.Flags().StringVar(&containerConfig, "container-config", "", containerConfigFlagShort)
	return cmd
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	// A real tty check: /dev/null is a character device too, and treating
	// it as a terminal makes prompts read EOF instead of taking the
	// non-interactive path.
	return term.IsTerminal(int(f.Fd()))
}
