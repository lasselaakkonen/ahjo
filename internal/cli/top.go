package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
	"github.com/lasselaakkonen/ahjo/internal/lockfile"
	"github.com/lasselaakkonen/ahjo/internal/mirror"
	"github.com/lasselaakkonen/ahjo/internal/paths"
	"github.com/lasselaakkonen/ahjo/internal/ports"
	"github.com/lasselaakkonen/ahjo/internal/registry"
	"github.com/lasselaakkonen/ahjo/internal/tui/top"
)

func newTopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "top",
		Short: "Open the Miller-columns TUI: repos · worktrees · details",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			// Bring every running container's ~/.ahjo snapshot current at
			// launch, so the TUI (and each container's statusline) opens
			// against fresh state. Best-effort.
			refreshAllRunningForTop()
			deps := top.Deps{
				ResolveContainerName: resolveContainerName,
				HostStatus:           hostStatusForTop,
				ToggleExpose:         toggleExposeForTop,
				StartStop:            startStopForTop,
				IDEs:                 idesForTop,
				Terminals:            terminalsForTop,
				LoadSnapshot:         loadSnapshotInVM,
				LoadBranchStatus: func(br registry.Branch) (top.BranchStatus, error) {
					return fetchBranchStatusInVM(br.Slug)
				},
				RefreshAhjoState: refreshAhjoStateForTopSlug,
			}
			_, err := tea.NewProgram(top.New(deps)).Run()
			return err
		},
	}
}

// newTopRefreshAllCmd is the hidden `ahjo top-refresh-all` RPC the Mac TUI
// invokes once at launch (via `limactl shell ahjo`) to bring every running
// container's ~/.ahjo snapshot current. Bare-Linux `top` calls
// refreshAllRunningForTop directly.
func newTopRefreshAllCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "top-refresh-all",
		Short:  "internal: refresh ahjo-state in every running container for the TUI",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			refreshAllRunningForTop()
			return nil
		},
	}
}

// newTopRefreshCmd is the hidden `ahjo top-refresh <slug>` RPC the Mac TUI
// invokes when a running container is selected, to re-push just that
// container's ~/.ahjo snapshot. Bare-Linux wires refreshAhjoStateForTopSlug
// into Deps.RefreshAhjoState directly.
func newTopRefreshCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "top-refresh <slug>",
		Short:  "internal: refresh one container's ahjo-state for the TUI",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE: func(_ *cobra.Command, args []string) error {
			return refreshAhjoStateForTopSlug(args[0])
		},
	}
}

// refreshAhjoStateForTopSlug re-renders and pushes one branch's ~/.ahjo
// snapshot, looked up by slug, when its container is running. Backs the
// `top-refresh <slug>` RPC and the bare-Linux per-selection Deps hook. A
// not-running or unknown container is a no-op, not an error.
func refreshAhjoStateForTopSlug(slug string) error {
	reg, err := registry.Load()
	if err != nil {
		return err
	}
	for i := range reg.Branches {
		if reg.Branches[i].Slug == slug {
			refreshRunningBranch(reg, &reg.Branches[i])
			return nil
		}
	}
	return nil
}

// refreshAllRunningForTop pushes a fresh ~/.ahjo snapshot to every running
// container. Runs at `top` launch. Concurrent + best-effort: one slow or dead
// container can't stall the others or the launch.
func refreshAllRunningForTop() {
	reg, err := registry.Load()
	if err != nil {
		fmt.Fprintf(cobraOutErr(), "warn: ahjo-state refresh-all: %v\n", err)
		return
	}
	var wg sync.WaitGroup
	for i := range reg.Branches {
		br := &reg.Branches[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			refreshRunningBranch(reg, br)
		}()
	}
	wg.Wait()
}

// refreshRunningBranch refreshes one branch's snapshot iff its container is
// running — `incus file push` needs a live instance. Shared by the launch-all
// and per-slug top paths.
func refreshRunningBranch(reg *registry.Registry, br *registry.Branch) {
	name, err := resolveContainerName(br)
	if err != nil {
		return
	}
	if status, err := incus.ContainerStatus(name); err != nil || !strings.EqualFold(status, "Running") {
		return
	}
	var mirrorTarget string
	if repo := reg.FindRepo(br.Repo); repo != nil {
		mirrorTarget = repo.MacMirrorTarget
	}
	alias := br.Slug
	if len(br.Aliases) > 0 {
		alias = br.Aliases[0]
	}
	refreshAhjoStateByName(name, br.Slug, alias, mirrorTarget)
}

// loadSnapshotInVM builds a TUI snapshot from in-process state — registry +
// ports on disk plus incus probes for each branch container. The Mac side
// reaches this via `ahjo top-state --json`, which calls the same function;
// bare-Linux `ahjo top` calls it directly through Deps.LoadSnapshot.
func loadSnapshotInVM() (top.Snapshot, error) {
	var snap top.Snapshot
	reg, err := registry.Load()
	if err != nil {
		return snap, err
	}
	snap.Repos = reg.Repos
	snap.Branches = reg.Branches

	pp, err := ports.Load()
	if err != nil {
		return snap, err
	}
	snap.PortsByBranch = make(map[string][]ports.Allocation, len(reg.Branches))
	for i := range reg.Branches {
		slug := reg.Branches[i].Slug
		allocs := pp.AllocationsForSlug(slug)
		if len(allocs) > 0 {
			snap.PortsByBranch[slug] = allocs
		}
	}

	snap.Containers = make(map[string]bool, len(reg.Branches))
	snap.ContainersRunning = make(map[string]bool, len(reg.Branches))
	snap.ContainerStates = make(map[string]string, len(reg.Branches))
	snap.ForwardsByBranch = make(map[string][]top.Forward, len(reg.Branches))
	for i := range reg.Branches {
		br := &reg.Branches[i]
		name, err := resolveContainerName(br)
		if err != nil {
			continue
		}
		// ContainerStatus returns "" for unknown (== not registered),
		// "Running" / "Stopped" / "Frozen" otherwise, so it subsumes
		// the existence check.
		status, err := incus.ContainerStatus(name)
		if err != nil {
			continue
		}
		snap.Containers[br.Slug] = status != ""
		snap.ContainersRunning[br.Slug] = strings.EqualFold(status, "Running")
		if status != "" {
			snap.ContainerStates[br.Slug] = status
			// Forwards live in proxy-device config (not ports.json), so read
			// them live. Only store when present to keep the JSON lean — the
			// details pane renders an absent entry as "-".
			if devs, err := incus.ListProxyDevices(name); err == nil {
				if pairs := forwardPairs(devs); len(pairs) > 0 {
					fwds := make([]top.Forward, len(pairs))
					for i, p := range pairs {
						fwds[i] = top.Forward{Container: p.Container, Host: p.Host}
					}
					snap.ForwardsByBranch[br.Slug] = fwds
				}
			}
		}
	}

	// Mirror state is host-side now: the state file names the mirrored
	// branch, the daemon's lock says whether it is being served.
	if ms, err := mirror.LoadState(); err == nil && ms != nil {
		snap.MirrorSlug = ms.Slug
		snap.MirrorAlive = !ms.Stopping && mirror.DaemonAlive()
	}

	snap.Harnesses, snap.LastHarness = harnessesForTop()
	return snap, nil
}

// harnessesForTop returns the rows of the TUI's harness picker and the harness
// launched most recently ("" when none was). Runs on every tick, so it only
// reads small files. A broken config.toml gives the Claude-only default, and
// warnings are dropped because they would land on top of the TUI; the launch
// itself reports both.
func harnessesForTop() ([]top.Harness, harness.ID) {
	enabled, _ := loadEnabledHarnesses(io.Discard)
	rows := make([]top.Harness, len(enabled))
	for i, h := range enabled {
		rows[i] = top.Harness{ID: h.ID, Name: h.Name, LoggedIn: harness.LoggedIn(h.ID)}
	}
	last, _ := os.ReadFile(paths.LastHarnessPath())
	return rows, harness.ID(strings.TrimSpace(string(last)))
}

func hostStatusForTop() top.HostStatus {
	if runtimeIsLinux() {
		return top.HostStatus{
			Title: "host",
			Lines: []string{"linux (native or in-VM)"},
		}
	}
	return defaultMacHostStatus()
}

// newTopToggleExposeCmd is the hidden `ahjo top-toggle-expose <slug>` RPC
// endpoint the Mac TUI invokes via `limactl shell ahjo` to fold expose
// state via toggleExposeForTop. Stdout is the one-line status string the
// TUI flashes; on success it's printed bare so the Mac side can read it.
func newTopToggleExposeCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "top-toggle-expose <slug>",
		Short:  "internal: toggle expose for one branch slug; print status",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := registry.Load()
			if err != nil {
				return err
			}
			var br *registry.Branch
			for i := range reg.Branches {
				if reg.Branches[i].Slug == args[0] {
					br = &reg.Branches[i]
					break
				}
			}
			if br == nil {
				return fmt.Errorf("no branch with slug %q", args[0])
			}
			msg, err := toggleExposeForTop(br)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
}

// startStopForTop flips the container between running and stopped based on
// its current incus status. Uses the same single-flight lockfile as the
// other lifecycle ops so it can't race a create/rm subprocess.
func startStopForTop(br *registry.Branch) (string, error) {
	release, err := lockfile.Acquire()
	if err != nil {
		return "", err
	}
	defer release()

	containerName, err := resolveContainerName(br)
	if err != nil {
		return "", err
	}
	status, err := incus.ContainerStatus(containerName)
	if err != nil {
		return "", err
	}
	if status == "" {
		return "", fmt.Errorf("container %s not found", containerName)
	}
	if strings.EqualFold(status, "Running") {
		if err := incus.Stop(containerName); err != nil {
			return "", err
		}
		return "stopped " + containerName, nil
	}
	// Strip any ssh-agent device left in the stopped config so the container
	// never boots with it. No re-attach here: the next ahjo shell / ahjo
	// claude attaches when policy allows, and ahjo ssh / ahjo ide get the
	// agent through the ssh-config's ForwardAgent, not this device.
	if err := stripSSHAgent(containerName); err != nil {
		return "", err
	}
	if err := startContainer(containerName); err != nil {
		return "", err
	}
	return "started " + containerName, nil
}

// newTopStartStopCmd is the hidden `ahjo top-start-stop <slug>` RPC the Mac
// TUI invokes via `limactl shell ahjo` to drive startStopForTop. Mirrors
// newTopToggleExposeCmd: stdout is the one-line flash text on success.
func newTopStartStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "top-start-stop <slug>",
		Short:  "internal: start or stop the container for one branch slug",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := registry.Load()
			if err != nil {
				return err
			}
			var br *registry.Branch
			for i := range reg.Branches {
				if reg.Branches[i].Slug == args[0] {
					br = &reg.Branches[i]
					break
				}
			}
			if br == nil {
				return fmt.Errorf("no branch with slug %q", args[0])
			}
			msg, err := startStopForTop(br)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
}

// toggleExposeForTop flips the branch's container between "all listening
// ports exposed" and "no ports exposed". The state is observed from the
// container's current proxy devices: if any auto- or manual- expose device
// exists, we strip them all; otherwise we add an auto-expose proxy for every
// TCP listener inside the container above the configured min_port (skipping
// SSH).
func toggleExposeForTop(br *registry.Branch) (string, error) {
	release, err := lockfile.Acquire()
	if err != nil {
		return "", err
	}
	defer release()

	containerName, err := resolveContainerName(br)
	if err != nil {
		return "", err
	}

	devices, err := incus.ListProxyDevices(containerName)
	if err != nil {
		return "", err
	}

	var exposed []incus.ProxyDevice
	for _, d := range devices {
		if strings.HasPrefix(d.Name, autoExposeDevicePrefix) ||
			strings.HasPrefix(d.Name, "ahjo-expose-") {
			exposed = append(exposed, d)
		}
	}

	var msg string
	if len(exposed) > 0 {
		msg, err = removeAllExposed(containerName, br.Slug, exposed)
	} else {
		msg, err = forceExposeAllListening(containerName, br)
	}
	if err != nil {
		return "", err
	}
	// Mirror the CLI expose path (expose.go): re-render the in-container
	// ahjo-state snapshot so a top-driven toggle lands in ~/.ahjo immediately,
	// not just on the next shell/claude attach. Best-effort by contract.
	alias := br.Slug
	if len(br.Aliases) > 0 {
		alias = br.Aliases[0]
	}
	refreshAhjoState(alias)
	return msg, nil
}

// removeAllExposed deletes every auto/manual expose proxy device on the
// container and frees its port allocation. Returns a flash-friendly summary.
func removeAllExposed(containerName, slug string, exposed []incus.ProxyDevice) (string, error) {
	pp, err := ports.Load()
	if err != nil {
		return "", err
	}
	for _, d := range exposed {
		if err := incus.RemoveDevice(containerName, d.Name); err != nil {
			return "", err
		}
		cport, ok := portFromAddr(d.Connect)
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(d.Name, autoExposeDevicePrefix):
			pp.FreePurpose(slug, ports.AutoExposePrefix+strconv.Itoa(cport))
		case strings.HasPrefix(d.Name, "ahjo-expose-"):
			pp.FreePurpose(slug, ports.ExposePrefix+strconv.Itoa(cport))
		}
	}
	if err := pp.Save(); err != nil {
		return "", err
	}
	return fmt.Sprintf("unexposed %d port(s)", len(exposed)), nil
}

// forceExposeAllListening mirrors the add-half of reconcileAutoExpose but
// bypasses the global/customizations.ahjo "enabled" check so the user's `e`
// toggle works even when auto-expose is disabled by config.
func forceExposeAllListening(containerName string, br *registry.Branch) (string, error) {
	listening, err := containerListeningPorts(containerName)
	if err != nil {
		return "", fmt.Errorf("scan listening ports: %w", err)
	}

	devices, err := incus.ListProxyDevices(containerName)
	if err != nil {
		return "", err
	}
	have := autoDevicesByPort(devices)

	pp, err := ports.Load()
	if err != nil {
		return "", err
	}

	const minPort = 1024
	added := 0
	for _, cport := range listening {
		if cport == 22 || cport < minPort {
			continue
		}
		if _, exists := have[cport]; exists {
			continue
		}
		hostPort, err := pp.Allocate(br.Slug, ports.AutoExposePrefix+strconv.Itoa(cport))
		if err != nil {
			return "", err
		}
		if err := incus.AddProxyDevice(
			containerName,
			autoExposeDevicePrefix+strconv.Itoa(cport),
			fmt.Sprintf("tcp:127.0.0.1:%d", hostPort),
			fmt.Sprintf("tcp:127.0.0.1:%d", cport),
		); err != nil {
			return "", err
		}
		added++
	}
	if err := pp.Save(); err != nil {
		return "", err
	}
	if added == 0 {
		return "no listening ports to expose", nil
	}
	return fmt.Sprintf("exposed %d port(s)", added), nil
}
