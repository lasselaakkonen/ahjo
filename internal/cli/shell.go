package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/lasselaakkonen/ahjo/internal/ahjocontainer"
	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/idmap"
	"github.com/lasselaakkonen/ahjo/internal/incus"
	"github.com/lasselaakkonen/ahjo/internal/lockfile"
	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/registry"
	"github.com/lasselaakkonen/ahjo/internal/terminal"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
)

// Shared by shell and every harness command.
const (
	updateFlagUsage = "destroy the existing container before attaching and recreate it from the repo's default-branch container"
	forceFlagUsage  = "with --update, skip the /repo cleanliness check and recreate even when uncommitted/unpushed work is present"
)

func newShellCmd() *cobra.Command {
	var update bool
	var force bool
	cmd := &cobra.Command{
		Use:   "shell <alias>",
		Short: "Start (if needed) and attach an interactive shell to the branch's container",
		Long: `Start the container if needed, wire SSH proxy + sshd, attach an interactive
bash via ` + "`incus exec --force-interactive`" + ` as the in-container ` + "`ubuntu`" + ` user
in /repo. Use ` + "`ahjo claude`" + ` to launch ` + "`claude`" + ` instead.

Pass --update to discard the existing container before attaching: ahjo stops
it, deletes it, and recreates it from the repo's default-branch container
(running ` + "`git checkout -b <branch>`" + ` again on the fresh COW copy). The
host-keys, registry entry, and ssh port are preserved. The default branch itself
can't be recreated this way, not even with --force: its container is the one the
others are copied from.

Before recreating with --update, ahjo inspects /repo for uncommitted/unpushed
work (starting a stopped container for the check, after prompting). If /repo
is dirty — or the user declines the start prompt — the command refuses to
proceed; pass --force to skip the check and recreate anyway.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runShell(cmd.Context(), args[0], update, force)
		},
	}
	cmd.Flags().BoolVar(&update, "update", false, updateFlagUsage)
	cmd.Flags().BoolVar(&force, "force", false, forceFlagUsage)
	return cmd
}

func runShell(ctx context.Context, alias string, update, force bool) error {
	// A broken config.toml doesn't block the shell; branchEnv reports it.
	enabled, _ := loadEnabledHarnesses(cobraOutErr())
	br, containerName, err := prepareBranchContainer(ctx, alias, update, force, "", enabled, "")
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
	if err := runPostAttach(ctx, containerName, dcConf, env); err != nil {
		return err
	}
	// Refresh the ahjo-state snapshots so a claude launched from this shell
	// starts with current bridge state for its on-demand reads and statusline.
	refreshAhjoState(alias)
	code, err := incus.ExecAttachWait(containerName, 1000, env, paths.RepoMountPath, "bash", "-l")
	showPostAttachStatus(br, containerName)
	if err != nil {
		return err
	}
	if code != 0 {
		os.Exit(code)
	}
	return nil
}

// prepareBranchContainer resolves the branch by alias, ensures its container
// exists (recreating from the default-branch base when missing or --update),
// starts it, wires the ssh proxy + sshd, installs missing harnesses and passes
// their logins in, and reconciles auto-expose. Returns the branch row and the
// resolved container name ready for an attach call.
//
// enabled is the harness set the container should have; launch is the one about
// to be started ("" for a plain shell). See prepareHarnesses.
//
// containerConfig is forwarded to EnsureBranch's auto-add path
// (--container-config: built-in stack name / repo-local .ahjo/<name>.json /
// host path / "bare"). Pass "" to fall back to the standard resolution
// (in-repo ahjocontainer.json or interactive picker on a TTY). Ignored
// when the repo or branch is already registered.
func prepareBranchContainer(ctx context.Context, alias string, update, force bool, containerConfig string, enabled []harness.Harness, launch harness.ID) (*registry.Branch, string, error) {
	if _, err := EnsureBranch(ctx, alias, containerConfig); err != nil {
		return nil, "", err
	}
	reg, err := registry.Load()
	if err != nil {
		return nil, "", err
	}
	br := reg.FindBranchByAlias(alias)
	if br == nil {
		return nil, "", fmt.Errorf("internal: just-ensured branch %q not in registry", alias)
	}

	containerName := br.IncusName
	if containerName == "" {
		return nil, "", fmt.Errorf("registry row for %q has no incus_name; recreate with `ahjo rm %s && ahjo create`", alias, alias)
	}

	// Before anything is stopped or deleted, and regardless of --force.
	if update && isRepoBase(reg.FindRepo(br.Repo), containerName) {
		return nil, "", updateBaseError(reg.FindRepo(br.Repo), alias)
	}
	exists, err := incus.ContainerExists(containerName)
	if err != nil {
		return nil, "", err
	}
	// Also before --update deletes: with no base to copy, the branch container
	// would be gone for good.
	if update || !exists {
		if err := requireRepoBase(reg.FindRepo(br.Repo), br); err != nil {
			return nil, "", err
		}
	}
	if update {
		if exists {
			if err := ensureRepoCleanOrForce(ctx, br, "recreate", force); err != nil {
				return nil, "", err
			}
			if err := stopAndRemoveMirror(containerName); err != nil {
				fmt.Fprintf(cobraOutErr(), "warn: stop mirror on %s: %v\n", containerName, err)
			}
			fmt.Printf("→ incus stop %s\n", containerName)
			_ = incus.Stop(containerName)
			fmt.Printf("→ incus delete --force %s\n", containerName)
			if err := incus.ContainerDeleteForce(containerName); err != nil {
				return nil, "", fmt.Errorf("delete container: %w", err)
			}
			exists = false
		}
	}
	if !exists {
		repo := reg.FindRepo(br.Repo) // non-nil: requireRepoBase checked
		fmt.Printf("container %q not found; recreating from base %s...\n", containerName, repo.BaseContainerName)
		if err := cloneFromBase(ctx, repo, br); err != nil {
			return nil, "", err
		}
	}
	// Remove a PAT older ahjo versions persisted in Incus config; it is now
	// injected per session by branchEnv.
	scrubLegacyRepoToken(reg.FindRepo(br.Repo), containerName, baseContainerFor(reg, br.Repo))

	// A stopped container boots with whatever ssh-agent device its config
	// holds, so strip it before Start; applySSHAgentPolicy below re-creates it
	// only when policy allows. A running container is left alone here (other
	// attached sessions may be using the agent) and reconciled below.
	status, err := incus.ContainerStatus(containerName)
	if err != nil {
		return nil, "", err
	}
	if !strings.EqualFold(status, "Running") {
		if err := stripSSHAgent(containerName); err != nil {
			return nil, "", err
		}
	}
	if err := startContainer(containerName); err != nil {
		return nil, "", err
	}
	if err := incus.WaitReady(ctx, containerName, 30*time.Second); err != nil {
		return nil, "", err
	}
	// Refresh ssh-agent post-start: Lima's host SSH_AUTH_SOCK path changes
	// per session, and bind=container proxy devices must be attached while
	// the container is running. Skip (and strip any existing device) when an
	// HTTPS+PAT origin already covers the repo's git — the agent would only add
	// attack surface there. See shouldForwardAgent. A failed attach only warns;
	// a failed strip aborts so the session never starts with the agent.
	repo := reg.FindRepo(br.Repo)
	cfg, _ := config.Load()
	if err := applySSHAgentPolicy(ctx, containerName, repo, cfg); err != nil {
		if errors.Is(err, errAgentStrip) {
			return nil, "", err
		}
		fmt.Fprintf(cobraOutErr(), "warn: ssh-agent proxy: %v\n", err)
	}
	// Before this function's own lockfile.Acquire (auto-expose below), so the
	// lock is free for the backfill.
	syncRepoHasToken(br.Repo)
	// Paste-shim wiring is also post-start (bind=container proxy + file
	// push). Old branch containers self-heal on their next ahjo shell /
	// ahjo claude run because both helpers are idempotent.
	if err := attachPasteShim(containerName); err != nil {
		fmt.Fprintf(cobraOutErr(), "warn: paste shim: %v\n", err)
	}
	if err := incus.AddProxyDevice(
		containerName, "ahjo-ssh",
		fmt.Sprintf("tcp:127.0.0.1:%d", br.SSHPort),
		"tcp:127.0.0.1:22",
	); err != nil {
		return nil, "", err
	}
	if _, err := incus.Exec(containerName, "systemctl", "start", "ssh"); err != nil {
		// non-fatal: maybe systemd not up yet, or already running
		fmt.Fprintf(cobraOutErr(), "warn: could not start sshd: %v\n", err)
	}

	// Before a fresh login is written below, and before any lifecycle hook runs.
	scrubClonedLogins(ctx, containerName)
	// Before the lifecycle hooks, which may call a harness, and outside the
	// lockfile section below: this can download and renew logins.
	if err := prepareHarnesses(ctx, containerName, enabled, launch); err != nil {
		return nil, "", err
	}

	// ahjocontainer.json's postStartCommand fires every time the container
	// starts (not just on first creation). Re-parse on each start — one
	// extra `incus exec ... cat` and we never have a cache to invalidate.
	if dcConf, err := loadDevcontainerSafe(containerName); err != nil {
		return nil, "", err
	} else if dcConf != nil {
		// skip is reported once by the attaching caller, not here.
		env, _, _ := branchEnv(containerName, dcConf)
		if err := ahjocontainer.RunLifecycle(
			ctx, containerName, ahjocontainer.StagePostStart, dcConf.PostStartCommand,
			1000, env, paths.RepoMountPath, cobraOut(),
		); err != nil {
			return nil, "", err
		}
	}

	// Auto-expose: reconcile proxy devices for any pre-existing listeners.
	// Best-effort — failures here must not block the user from getting their
	// shell.
	release, err := lockfile.Acquire()
	if err != nil {
		fmt.Fprintf(cobraOutErr(), "warn: auto-expose skipped: %v\n", err)
	} else {
		if err := reconcileAutoExpose(cobraOut(), br); err != nil {
			fmt.Fprintf(cobraOutErr(), "warn: auto-expose: %v\n", err)
		}
		release()
	}

	return br, containerName, nil
}

// isRepoBase reports whether container is repo's default-branch container, the
// one all its branches are copied from.
func isRepoBase(repo *registry.Repo, container string) bool {
	return repo != nil && repo.BaseContainerName != "" && repo.BaseContainerName == container
}

func updateBaseError(repo *registry.Repo, alias string) error {
	repoAlias := repo.Aliases[0]
	return fmt.Errorf("%s is the default branch of %s, and its container is the one other branches are copied from: "+
		"--update would delete it with nothing to recreate it from, so it is refused even with --force.\n"+
		"To refresh the code and dependencies, run `ahjo repo pull %s`. To rebuild from the current ahjo-base image, "+
		"push your work, then run `ahjo repo rm %s` and `ahjo repo add %s`", alias, repoAlias, repoAlias, repoAlias, repo.Remote)
}

// requireRepoBase checks that br's container can be copied from its repo's
// base: that a base is known, isn't br's own container, and exists.
func requireRepoBase(repo *registry.Repo, br *registry.Branch) error {
	if repo == nil {
		return fmt.Errorf("internal: branch %q references missing repo %q", br.Aliases[0], br.Repo)
	}
	if repo.BaseContainerName == "" {
		return fmt.Errorf("repo %q has no base container; recreate with `ahjo repo rm %s && ahjo repo add %s`", repo.Name, repo.Aliases[0], repo.Remote)
	}
	if !isRepoBase(repo, br.IncusName) {
		exists, err := incus.ContainerExists(repo.BaseContainerName)
		if err != nil || exists {
			return err
		}
	}
	return fmt.Errorf("container %s, which holds the default branch of %s and is what its branches are copied from, no longer exists.\n"+
		"Re-add the repo with `ahjo repo rm %s` and `ahjo repo add %s`. If other branches still have containers, "+
		"push their work first: `repo rm` deletes them too, and asks for --force",
		repo.BaseContainerName, repo.Aliases[0], repo.Aliases[0], repo.Remote)
}

// loadDevcontainerSafe wraps ahjocontainer.LoadFromContainer with a warning
// path: a parse / read failure is logged but not fatal at attach time. The
// only attach-blocking case is a present-but-unsupported config; that's
// reported as an error so the user knows to fix it.
func loadDevcontainerSafe(container string) (*ahjocontainer.Config, error) {
	cfg, found, err := ahjocontainer.LoadFromContainer(container)
	if err != nil {
		if found {
			// parsed-but-rejected (e.g. `image:` declared) — surface so
			// the user fixes the file before next start.
			return nil, err
		}
		fmt.Fprintf(cobraOutErr(), "warn: read ahjocontainer.json: %v\n", err)
		return nil, nil
	}
	if cfg != nil {
		if msg := cfg.CheckRemoteUser("ubuntu"); msg != "" {
			fmt.Fprintln(cobraOutErr(), msg)
		}
	}
	return cfg, nil
}

// runPostAttach runs cfg.PostAttachCommand right before ahjo execs into
// the user's shell. Sequential with the rest of the prep flow; failure
// aborts the attach so the user sees the error rather than a silent
// half-launch.
func runPostAttach(ctx context.Context, container string, cfg *ahjocontainer.Config, env map[string]string) error {
	if cfg == nil {
		return nil
	}
	return ahjocontainer.RunLifecycle(
		ctx, container, ahjocontainer.StagePostAttach, cfg.PostAttachCommand,
		1000, env, paths.RepoMountPath, cobraOut(),
	)
}

// applyRawIdmap stops the container, sets the per-container raw.idmap that
// maps the in-VM host UID/GID onto the container's `ubuntu` user, and starts
// it back up. raw.idmap is honored at next start, so the stop/start cycle is
// what makes it take effect on a container that's currently running.
//
// See CONTAINER-ISOLATION.md "Workspace UID mapping" for the host-side
// mechanics ahjo wires (subuid/subgid + the per-container raw.idmap value).
func applyRawIdmap(containerName string) error {
	val := idmap.RawIdmapValue(os.Getuid(), os.Getgid())
	if err := incus.Stop(containerName); err != nil {
		return fmt.Errorf("stop %s before raw.idmap: %w", containerName, err)
	}
	if err := incus.ConfigSet(containerName, "raw.idmap", val); err != nil {
		return fmt.Errorf("set raw.idmap on %s: %w", containerName, err)
	}
	return nil
}

// branchEnv builds the env map propagated into the container at attach time:
// global cfg.ForwardEnv ∪ the customizations.ahjo.forward_env names from the
// parsed ahjocontainer.json that are also in the repo's registry
// ApprovedForwardEnv (see forwardenv.go — the in-container file can request
// names but never grant them). Values resolve against the per-repo .env
// (highest precedence), then tokenstore.Resolver (process env, then
// ~/.ahjo/.env). Keys that aren't set anywhere fall through silently. While
// opencode is enabled, the names in cfg.OpencodeEnv count as global too, so
// every session has the keys and any agent can call opencode. dcConf
// may be nil when the repo has no ahjocontainer.json; the global default
// still applies.
//
// Requested names that are not approved (or not valid env names), and
// opencode_env names that are never forwarded, are
// returned in skip instead of being forwarded; branchEnv never prompts.
// Callers that attach report skip once (skip.report); the postStart pass in
// prepareBranchContainer ignores it so the hint isn't printed twice.
//
// Per-repo overrides come from ~/.ahjo-shared/repo-env/<slug>.env, populated
// by `ahjo repo add` (PAT prompt) and `ahjo repo set-token`. The file lives
// under the shared dir so it sits on the user's actual host (Mac home via
// virtiofs, or Linux home on bare-metal) rather than inside the Lima VM disk.
// The repo is resolved from containerName via the registry; if no row exists
// only the process env / ~/.ahjo/.env are consulted and the approved list is
// empty.
func branchEnv(containerName string, dcConf *ahjocontainer.Config) (env map[string]string, skip forwardEnvSkip, err error) {
	gcfg, err := config.Load()
	if err != nil {
		return nil, forwardEnvSkip{}, err
	}

	var approved []string
	repoEnv := map[string]string{}
	slug := ""
	if repo := repoForContainer(containerName); repo != nil {
		slug = repo.Name
		approved = repo.ApprovedForwardEnv
		if len(repo.Aliases) > 0 {
			skip.RepoAlias = repo.Aliases[0]
		}
		if err := tokenstore.LoadInto(paths.SlugEnvPath(repo.Name), repoEnv); err != nil {
			fmt.Fprintf(cobraOutErr(), "warn: load per-repo env for %s: %v\n", repo.Name, err)
		}
	}

	apiKeys, refused := opencodeForwardEnv(gcfg)
	global := slices.Concat(gcfg.ForwardEnv, apiKeys)
	allowed, pending, invalid := partitionForwardEnv(global, approved, requestedForwardEnv(dcConf))
	skip.Pending, skip.Invalid = pending, invalid

	lookup, lerr := tokenstore.Resolver()
	if lerr != nil {
		fmt.Fprintf(cobraOutErr(), "warn: read %s: %v\n", tokenstore.Path(), lerr)
	}
	env = resolveForwardEnv(forwardEnvKeys(global, allowed), repoEnv, lookup)
	// The repo PAT is injected per exec (shell, claude, postAttach,
	// postStart), never stored on the container.
	if slug != "" {
		if tok, ok, _ := repoToken(slug); ok {
			env = withRepoToken(env, tok)
		}
	}
	forwardTerminalEnv(env)
	for _, r := range refused {
		skip.Refused = append(skip.Refused, refusedKey{r, stillForwarded(r.Name, env, repoEnv, gcfg.ForwardEnv, allowed)})
	}
	return env, skip, nil
}

// forwardTerminalEnv propagates the host terminal's identity into the attach
// env. incus exec carries only TERM, so TERM_PROGRAM/COLORTERM are otherwise
// absent inside the container and Claude — unable to detect the terminal across
// the boundary — disables OSC 8 hyperlinks (clickable PR links, etc.). We
// pass the markers through, and when the host terminal is known to render OSC 8
// we also set FORCE_HYPERLINK=1, since Claude may not recognize the bare
// TERM_PROGRAM value on its own. Values already set via forward_env win (the
// loop above ran first), so this never clobbers an explicit override.
func forwardTerminalEnv(env map[string]string) {
	for _, k := range []string{"TERM_PROGRAM", "TERM_PROGRAM_VERSION", "COLORTERM"} {
		if _, set := env[k]; set {
			continue
		}
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	if _, set := env["FORCE_HYPERLINK"]; set {
		return
	}
	if slug, ok := terminal.Current(); ok && terminal.SupportsOSC8Hyperlinks(slug) {
		env["FORCE_HYPERLINK"] = "1"
	}
}

// baseContainerFor returns the default-branch container name of repoSlug,
// or "" when the repo row is missing.
func baseContainerFor(reg *registry.Registry, repoSlug string) string {
	if r := reg.FindRepo(repoSlug); r != nil {
		return r.BaseContainerName
	}
	return ""
}

// slugForContainer returns the slug of the repo that owns containerName, or
// "" when there is none.
func slugForContainer(containerName string) string {
	if repo := repoForContainer(containerName); repo != nil {
		return repo.Name
	}
	return ""
}

// repoForContainer maps an Incus container name back to the registry repo
// row that owns it (nil when there is none or the registry can't be read).
// The repo container is "ahjo-<slug>" and branch containers are
// "ahjo-<slug>-<branch-safe>"; both rows are queried via the registry rather
// than parsed out of the name (branch slugs themselves contain hyphens, so
// string-splitting is ambiguous).
func repoForContainer(containerName string) *registry.Repo {
	if containerName == "" {
		return nil
	}
	reg, err := registry.Load()
	if err != nil {
		return nil
	}
	return repoForContainerIn(reg, containerName)
}

// repoForContainerIn is repoForContainer against an already-loaded registry.
func repoForContainerIn(reg *registry.Registry, containerName string) *registry.Repo {
	for i := range reg.Repos {
		if reg.Repos[i].BaseContainerName == containerName {
			return &reg.Repos[i]
		}
	}
	for i := range reg.Branches {
		if reg.Branches[i].IncusName == containerName {
			return reg.FindRepo(reg.Branches[i].Repo)
		}
	}
	return nil
}
