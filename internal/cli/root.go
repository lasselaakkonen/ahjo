// Package cli wires every ahjo subcommand into a single cobra root.
package cli

import "github.com/spf13/cobra"

// NewRoot returns the cobra root with every subcommand attached.
func NewRoot(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "ahjo",
		Short:         "Manage sandboxed Claude Code branches across repos via Incus",
		SilenceUsage:  true,
		SilenceErrors: false,
		Version:       version,
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.PersistentPreRun = mirrorPreRun
	root.AddCommand(
		newInitCmd(),
		newUpdateCmd(),
		newRepoCmd(),
		newCreateCmd(),
		newShellCmd(),
		newClaudeCmd(),
		newCodexCmd(),
		newAgyCmd(),
		newOpencodeCmd(),
		newIDECmd(),
		newSSHCmd(),
		newExposeCmd(),
		newForwardCmd(),
		newMirrorCmd(),
		newMirrorDaemonCmd(),
		newLsCmd(),
		newTopCmd(),
		newTopStateCmd(),
		newBranchStatusCmd(),
		newTopToggleExposeCmd(),
		newTopStartStopCmd(),
		newTopRefreshAllCmd(),
		newTopRefreshCmd(),
		newRmCmd(),
		newRefreshBaseCmd(),
		newGCCmd(),
		newEnvCmd(),
		newDoctorCmd(),
		newHarnessCmd(),
		newNukeCmd(),
	)
	return root
}
