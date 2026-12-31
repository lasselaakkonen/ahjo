package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/devcontainer"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/incus"
	"github.com/lasselaakkonen/ahjo/internal/initflow"
	"github.com/lasselaakkonen/ahjo/internal/lockfile"
	"github.com/lasselaakkonen/ahjo/internal/registry"
)

// harnessSetup carries what the harness steps of init, `ahjo update` and
// `ahjo harness` need from the outside world, so tests can replace all of it.
type harnessSetup struct {
	ctx   context.Context
	in    io.Reader
	out   io.Writer
	isTTY bool // stdin is a terminal, so questions and logins are possible

	status  func(harness.ID) harness.HostStatus
	install func(io.Writer, harness.ID) error
	login   func(io.Writer, harness.ID) error

	baseImageExists  func() (bool, error)
	containers       func() (running, stopped []string, err error)
	removeCodexLogin func(ctx context.Context, container string) (bool, error)
}

func newHarnessSetup(ctx context.Context) *harnessSetup {
	return &harnessSetup{
		ctx:     ctx,
		in:      os.Stdin,
		out:     cobraOut(),
		isTTY:   isTerminal(os.Stdin),
		status:  harness.Host,
		install: harness.InstallHost,
		login: func(out io.Writer, id harness.ID) error {
			if id == harness.Claude {
				return claudeSetupToken(out)
			}
			return harness.LoginHost(out, id)
		},
		baseImageExists: func() (bool, error) {
			return incus.ImageAliasExists(devcontainer.AhjoBaseAlias)
		},
		containers:       ahjoContainers,
		removeCodexLogin: removeCopiedCodexLogin,
	}
}

func newHarnessCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "harness",
		Short: "Choose which coding agents ahjo containers get, and log in to them",
		Long: `ahjo can run several coding agents ("harnesses") side by side in each
container. You log in once per agent on the host (on macOS, the Lima VM), and
ahjo passes that login to the containers of every repo.

Claude Code is always enabled. Supported: ` + strings.Join(harnessIDs(), ", ") + `.
See docs/HARNESSES.md.`,
	}
	sub := func(use, short string, run func(*harnessSetup, harness.Harness) error) *cobra.Command {
		return &cobra.Command{
			Use:       use + " <id>",
			Short:     short,
			Args:      cobra.ExactArgs(1),
			ValidArgs: harnessIDs(),
			RunE: func(cmd *cobra.Command, args []string) error {
				h, ok := harness.Get(harness.ID(args[0]))
				if !ok {
					return fmt.Errorf("unknown harness %q (supported: %s)", args[0], strings.Join(harnessIDs(), ", "))
				}
				return run(newHarnessSetup(cmd.Context()), h)
			},
		}
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "Show which coding agents are enabled, installed and logged in",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return newHarnessSetup(cmd.Context()).list()
			},
		},
		sub("enable", "Enable a coding agent: install it on the host, log in, and pass the login to containers", (*harnessSetup).enableCommand),
		sub("login", "Log in to a coding agent on the host again", (*harnessSetup).loginCommand),
		sub("disable", "Stop passing a coding agent's login to containers", (*harnessSetup).disableCommand),
	)
	return cmd
}

func harnessIDs() []string {
	var ids []string
	for _, h := range harness.All() {
		ids = append(ids, string(h.ID))
	}
	return ids
}

// loadHarnesses reads the enabled harnesses from config.toml. unknown holds
// names this binary doesn't support.
func loadHarnesses() (enabled []harness.Harness, unknown []string, err error) {
	c, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	enabled, unknown = harness.Resolve(c.Harnesses)
	return enabled, unknown, nil
}

func hasHarness(hs []harness.Harness, id harness.ID) bool {
	return slices.ContainsFunc(hs, func(h harness.Harness) bool { return h.ID == id })
}

func saveHarness(id harness.ID, enabled bool) error {
	release, err := lockfile.Acquire()
	if err != nil {
		return err
	}
	defer release()
	return config.SetHarness(string(id), enabled)
}

// confirm asks a yes/no question. Enter means def; end of input means no.
//
// It reads byte by byte so that nothing typed ahead for a later question or a
// child process (the login) is swallowed by a buffer. Ctrl-C only cancels ctx,
// it doesn't interrupt a blocked read, hence the goroutine.
func (s *harnessSetup) confirm(question string, def bool) (bool, error) {
	hint := "[y/N]"
	if def {
		hint = "[Y/n]"
	}
	fmt.Fprintf(s.out, "  %s %s ", question, hint)

	type answer struct {
		line string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		line, err := readLineUnbuffered(s.in)
		done <- answer{line, err}
	}()
	select {
	case <-s.ctx.Done():
		fmt.Fprintln(s.out)
		return false, initflow.ErrAborted
	case a := <-done:
		if a.err != nil {
			fmt.Fprintln(s.out)
			if errors.Is(a.err, io.EOF) {
				return false, nil
			}
			return false, a.err
		}
		switch strings.ToLower(strings.TrimSpace(a.line)) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		}
		return false, nil
	}
}

func readLineUnbuffered(r io.Reader) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		n, err := r.Read(b)
		if n > 0 {
			if b[0] == '\n' {
				return string(line), nil
			}
			line = append(line, b[0])
			continue
		}
		if err != nil {
			return "", err
		}
	}
}

// describeHost is hostState plus the harness package's explanation, if any.
func describeHost(st harness.HostStatus) string {
	state := hostState(st)
	if st.Detail == "" || st.Detail == state {
		return state
	}
	return state + " (" + st.Detail + ")"
}

func hostState(st harness.HostStatus) string {
	switch {
	case !st.Installed && !st.LoggedIn:
		return "not installed"
	case !st.Installed:
		return "not installed, login found"
	case !st.LoggedIn:
		return "installed, not logged in"
	}
	return "installed, logged in"
}

// chooseStep asks which harnesses to enable. selected is the parsed
// --harnesses value; hasSelection tells "none" from an absent flag.
//
// NoConfirm, with its own questions on a TTY even under -y: the Mac shim always
// runs the in-VM init with -y, which would otherwise hide the choice.
func (s *harnessSetup) chooseStep(selected []harness.ID, hasSelection bool) initflow.Step {
	pending := func() ([]harness.Harness, error) {
		enabled, _, err := loadHarnesses()
		if err != nil {
			return nil, err
		}
		var out []harness.Harness
		for _, h := range harness.All() {
			if hasHarness(enabled, h.ID) || (hasSelection && !slices.Contains(selected, h.ID)) {
				continue
			}
			out = append(out, h)
		}
		return out, nil
	}
	return initflow.Step{
		Title:     "Choose coding agents",
		NoConfirm: true,
		Skip: func() (bool, string, error) {
			todo, err := pending()
			if err != nil {
				return false, "", err
			}
			if len(todo) > 0 && (hasSelection || s.isTTY) {
				return false, "", nil
			}
			enabled, _, err := loadHarnesses()
			if err != nil {
				return false, "", err
			}
			reason := "enabled: " + harnessNames(enabled)
			if len(todo) > 0 {
				reason += "; no terminal to ask about others (use --harnesses or `ahjo harness enable <id>`)"
			}
			return true, reason, nil
		},
		Action: func(io.Writer) error {
			todo, err := pending()
			if err != nil {
				return err
			}
			if !hasSelection {
				if todo, err = s.askHarnesses(todo); err != nil {
					return err
				}
			}
			for _, h := range todo {
				if err := saveHarness(h.ID, true); err != nil {
					return err
				}
				fmt.Fprintf(s.out, "  → enabled %s\n", h.Name)
			}
			s.noteExistingImage(todo)
			return nil
		},
	}
}

func harnessNames(hs []harness.Harness) string {
	names := make([]string, len(hs))
	for i, h := range hs {
		names[i] = h.Name
	}
	return strings.Join(names, ", ")
}

func (s *harnessSetup) askHarnesses(todo []harness.Harness) ([]harness.Harness, error) {
	names := harnessNames(todo)
	fmt.Fprintf(s.out, `
  ahjo can run several coding agents side by side in every container.

  To use %s, you log in once on this host, and ahjo passes that login to
  the containers of every repo. You never have to log in per repo or per
  container. Logging in, and renewing the login later, needs the agent's CLI
  here too, so ahjo installs it on this host if it is missing.

  Found on this host:
`, names)
	status := map[harness.ID]harness.HostStatus{}
	for _, h := range harness.All() {
		if h.ID == harness.Claude {
			fmt.Fprintf(s.out, "    ✓ %-14s always enabled\n", h.Name)
			continue
		}
		st := s.status(h.ID)
		status[h.ID] = st
		mark := "–"
		if st.Installed {
			mark = "✓"
		}
		fmt.Fprintf(s.out, "    %s %-14s %s\n", mark, h.Name, describeHost(st))
	}
	fmt.Fprintln(s.out)

	var chosen []harness.Harness
	for _, h := range todo {
		// Being installed isn't consent to pass its login to containers, so
		// this is a question even then.
		question := "Install " + h.Name + "?"
		def := false
		if st := status[h.ID]; st.Installed {
			question = "Use " + h.Name + " in ahjo containers?"
			def = !st.ReplacesLogin
		}
		if status[h.ID].ReplacesLogin {
			fmt.Fprintf(s.out, "  ahjo can't pass your existing %s login to containers. Using %s here means replacing it;\n"+
				"  ahjo asks again before doing that.\n", h.Name, h.Name)
		}
		yes, err := s.confirm(question, def)
		if err != nil {
			return nil, err
		}
		if yes {
			chosen = append(chosen, h)
		} else {
			fmt.Fprintf(s.out, "  → skipped; enable it later with `ahjo harness enable %s`\n", h.ID)
		}
	}
	return chosen, nil
}

// noteExistingImage explains how newly enabled harnesses reach containers when
// ahjo-base was built without them. Rebuilding ahjo-base doesn't help existing
// repos: their branches are cloned from the repo's own base container.
func (s *harnessSetup) noteExistingImage(added []harness.Harness) {
	if len(added) == 0 {
		return
	}
	if exists, err := s.baseImageExists(); err == nil && !exists {
		return
	}
	names := harnessNames(added)
	fmt.Fprintf(s.out, "  → each existing container installs %s the next time you attach to it.\n"+
		"    To avoid a download per branch, attach once to the repo's default branch first\n"+
		"    (`ahjo shell <repo>@<default-branch>`); branches created after that inherit it.\n"+
		"    For repos you add later, `ahjo update` builds %s into the ahjo-base image.\n", names, names)
}

// setupSteps installs and logs in to each enabled harness besides Claude,
// which has its own steps. Problems warn instead of failing init: only Claude
// is required.
func (s *harnessSetup) setupSteps() []initflow.Step {
	var steps []initflow.Step
	for _, h := range harness.All() {
		if h.ID == harness.Claude {
			continue
		}
		steps = append(steps, initflow.Step{
			Title:     "Set up " + h.Name + " on this host (install and log in)",
			NoConfirm: true, // already agreed to in chooseStep
			Skip: func() (bool, string, error) {
				enabled, _, err := loadHarnesses()
				if err != nil {
					return false, "", err
				}
				if !hasHarness(enabled, h.ID) {
					return true, "not enabled", nil
				}
				if st := s.status(h.ID); st.Installed && st.LoggedIn {
					return true, describeHost(st), nil
				}
				return false, "", nil
			},
			Action: func(io.Writer) error {
				if err := s.setUp(h); err != nil {
					fmt.Fprintf(s.out, "  warn: %v\n  → %s is not ready yet; continuing. Try again with: ahjo harness login %s\n", err, h.Name, h.ID)
				}
				return nil
			},
		})
	}
	return steps
}

// setUp installs h and logs in, skipping what is already done.
func (s *harnessSetup) setUp(h harness.Harness) error {
	if err := s.ensureInstalled(h); err != nil {
		return err
	}
	if s.status(h.ID).LoggedIn {
		fmt.Fprintf(s.out, "  → using the existing %s login\n", h.Name)
		return nil
	}
	if !s.isTTY {
		fmt.Fprintf(s.out, "  warn: %s: %s, and there is no terminal to log in with. Run: ahjo harness login %s\n", h.Name, describeHost(s.status(h.ID)), h.ID)
		return nil
	}
	_, err := s.logIn(h)
	return err
}

// logIn runs h's login, asking first when that would overwrite a login ahjo
// can't pass on, or an API key stored next to one it can: the user may need it
// for other things.
// Declining only warns, and returns false.
func (s *harnessSetup) logIn(h harness.Harness) (bool, error) {
	if st := s.status(h.ID); st.ReplacesLogin {
		fmt.Fprintf(s.out, "  This host already has a %s login that ahjo can't pass to containers: %s.\n"+
			"  Logging in again replaces it for everything on this host that uses %s.\n", h.Name, st.Detail, h.Name)
		yes, err := s.confirm("Replace it?", false)
		if err != nil {
			return false, err
		}
		if !yes {
			fmt.Fprintf(s.out, "  warn: kept the existing login; %s in containers has no login until you run: ahjo harness login %s\n", h.Name, h.ID)
			return false, nil
		}
	}
	if s.status(h.ID).ReplacesAPIKey {
		fmt.Fprintf(s.out, "  The %s login on this host also includes an API key. Logging in again removes that key\n"+
			"  for everything on this host that uses %s.\n", h.Name, h.Name)
		yes, err := s.confirm("Log in again and remove the key?", false)
		if err != nil {
			return false, err
		}
		if !yes {
			fmt.Fprintf(s.out, "  → kept the existing %s login\n", h.Name)
			return false, nil
		}
	}
	if err := s.login(s.out, h.ID); err != nil {
		return false, err
	}
	return true, nil
}

func (s *harnessSetup) ensureInstalled(h harness.Harness) error {
	if s.status(h.ID).Installed {
		return nil
	}
	fmt.Fprintf(s.out, "  → installing %s\n", h.Name)
	return s.install(s.out, h.ID)
}

func (s *harnessSetup) list() error {
	enabled, unknown, err := loadHarnesses()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(s.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tENABLED\tHOST\tNOTE")
	for _, h := range harness.All() {
		st := s.status(h.ID)
		on := "no"
		if hasHarness(enabled, h.ID) {
			on = "yes"
		}
		note := st.Detail
		if note == "" && !st.ExpiresAt.IsZero() {
			note = "token valid until " + st.ExpiresAt.Local().Format("2006-01-02 15:04")
		}
		if note == hostState(st) {
			note = ""
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", h.ID, h.Name, on, hostState(st), note)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, name := range unknown {
		fmt.Fprintf(s.out, "warn: config.toml enables %q, which this ahjo version doesn't support\n", name)
	}
	return nil
}

func (s *harnessSetup) enableCommand(h harness.Harness) error {
	if h.ID == harness.Claude {
		fmt.Fprintln(s.out, "Claude Code is always enabled.")
		return nil
	}
	enabled, _, err := loadHarnesses()
	if err != nil {
		return err
	}
	if hasHarness(enabled, h.ID) {
		fmt.Fprintf(s.out, "%s is already enabled.\n", h.Name)
	} else {
		if err := saveHarness(h.ID, true); err != nil {
			return err
		}
		fmt.Fprintf(s.out, "Enabled %s. Its login is passed to the containers of every repo.\n", h.Name)
		s.noteExistingImage([]harness.Harness{h})
	}
	if err := s.setUp(h); err != nil {
		return fmt.Errorf("%s is enabled but not ready: %w (try again with: ahjo harness login %s)", h.Name, err, h.ID)
	}
	return nil
}

// loginCommand always logs in, also over a working login: that is how you
// switch accounts. It installs a missing CLI first, because init points here
// after a failed install too.
func (s *harnessSetup) loginCommand(h harness.Harness) error {
	if !s.isTTY {
		return fmt.Errorf("logging in to %s needs a terminal", h.Name)
	}
	if err := s.ensureInstalled(h); err != nil {
		return err
	}
	if done, err := s.logIn(h); err != nil || !done {
		return err
	}
	fmt.Fprintf(s.out, "Logged in to %s.\n", h.Name)
	enabled, _, err := loadHarnesses()
	if err != nil {
		return err
	}
	if !hasHarness(enabled, h.ID) {
		fmt.Fprintf(s.out, "It is not enabled for containers yet. Run: ahjo harness enable %s\n", h.ID)
	}
	return nil
}

func (s *harnessSetup) disableCommand(h harness.Harness) error {
	if h.ID == harness.Claude {
		return errors.New("can't disable Claude Code: ahjo needs it")
	}
	if err := saveHarness(h.ID, false); err != nil {
		return err
	}
	fmt.Fprintf(s.out, "Disabled %s. ahjo no longer passes its login to containers.\n"+
		"Existing containers keep the %s and login they already have. The login on this host is unchanged.\n", h.Name, h.Name)
	if h.ID != harness.Codex {
		return nil
	}
	fmt.Fprintln(s.out, "Copied logins expire within 10 days. Deleting a copy doesn't revoke it before that.")
	running, stopped, err := s.containers()
	if err != nil {
		fmt.Fprintf(s.out, "warn: could not list containers that may hold a copied login: %v\n", err)
		return nil
	}
	if len(stopped) > 0 {
		fmt.Fprintf(s.out, "Not running, so not checked for a copied login: %s\n", strings.Join(stopped, ", "))
	}
	if len(running) == 0 {
		return nil
	}
	if !s.isTTY {
		fmt.Fprintf(s.out, "Running, and may hold a copied login: %s\nRun this command on a terminal to remove it.\n", strings.Join(running, ", "))
		return nil
	}
	yes, err := s.confirm(fmt.Sprintf("Remove the copied %s login from %d running container(s)?", h.Name, len(running)), false)
	if err != nil || !yes {
		return err
	}
	failed := 0
	for _, c := range running {
		result := "nothing to remove (no login, or one ahjo didn't copy)"
		removed, err := s.removeCodexLogin(s.ctx, c)
		switch {
		case err != nil:
			failed++
			result = "failed: " + err.Error()
		case removed:
			result = "removed the copied login"
		}
		fmt.Fprintf(s.out, "  %s: %s\n", c, result)
	}
	if failed > 0 {
		return fmt.Errorf("could not check or remove the login in %d container(s)", failed)
	}
	return nil
}

// ahjoContainers lists the existing containers of registered repos.
func ahjoContainers() (running, stopped []string, err error) {
	reg, err := registry.Load()
	if err != nil {
		return nil, nil, err
	}
	var names []string
	for i := range reg.Repos {
		names = append(names, reg.Repos[i].BaseContainerName)
	}
	for i := range reg.Branches {
		names = append(names, reg.Branches[i].IncusName)
	}
	slices.Sort(names)
	for _, n := range slices.Compact(names) {
		if n == "" {
			continue
		}
		status, err := incus.ContainerStatus(n)
		if err != nil {
			return nil, nil, err
		}
		switch {
		case strings.EqualFold(status, "Running"):
			running = append(running, n)
		case status != "": // "" means the container is gone
			stopped = append(stopped, n)
		}
	}
	return running, stopped, nil
}

const containerCodexAuth = "/home/ubuntu/.codex/auth.json"

// removeCopiedCodexLoginScript deletes the auth.json at $1 only if it is a copy
// ahjo made: refresh_token is exactly "" and there is no API key. A missing or
// null refresh_token is not the same: an API-key login has no tokens at all,
// and is the user's own. ahjo never writes through a symlink, so whatever is
// behind one isn't its copy either. Prints one word, never file contents, and
// drops jq's errors because they can quote them.
const removeCopiedCodexLoginScript = `
if [ -L "$1" ] || [ -L "$(dirname "$1")" ]; then echo kept
elif [ ! -e "$1" ]; then echo absent
elif ! command -v jq >/dev/null 2>&1; then echo nojq
elif jq -e '.tokens.refresh_token == "" and ((.OPENAI_API_KEY // "") == "")' "$1" >/dev/null 2>&1; then
	rm -f -- "$1" && echo removed
else echo kept
fi`

// removeCopiedCodexLogin deletes the Codex login ahjo copied into a running
// container and reports whether there was one. The user's own login is kept.
func removeCopiedCodexLogin(ctx context.Context, container string) (removed bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, harnessExecTimeout)
	defer cancel()
	// As ubuntu, not root: the path is under a directory container code controls.
	out, err := incus.ExecInputContext(ctx, container, 1000, nil, nil,
		"sh", "-c", removeCopiedCodexLoginScript, "sh", containerCodexAuth)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "removed":
		return true, nil
	case "absent", "kept":
		return false, nil
	case "nojq":
		return false, errors.New("jq is not installed, so ahjo can't tell whose Codex login it is")
	}
	return false, errors.New("unexpected answer from the container")
}

// updateStep refreshes the host CLIs of enabled harnesses other than Claude.
// A failure only warns: the installed version keeps working.
func (s *harnessSetup) updateStep() initflow.Step {
	others := func() ([]harness.Harness, error) {
		enabled, _, err := loadHarnesses()
		return slices.DeleteFunc(enabled, func(h harness.Harness) bool { return h.ID == harness.Claude }), err
	}
	return initflow.Step{
		Title:      "Refresh the other enabled coding agents on this host",
		Note:       "re-runs each agent's official installer",
		DefaultYes: true,
		Skip: func() (bool, string, error) {
			hs, err := others()
			if err != nil {
				return false, "", err
			}
			return len(hs) == 0, "none enabled", nil
		},
		Action: func(io.Writer) error {
			hs, err := others()
			if err != nil {
				return err
			}
			for _, h := range hs {
				fmt.Fprintf(s.out, "  → %s\n", h.Name)
				if err := s.install(s.out, h.ID); err != nil {
					if s.ctx.Err() != nil {
						return initflow.ErrAborted
					}
					fmt.Fprintf(s.out, "  warn: could not refresh %s: %v; continuing\n", h.Name, err)
				}
			}
			return nil
		},
	}
}
