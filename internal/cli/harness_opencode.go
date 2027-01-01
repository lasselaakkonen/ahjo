package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/lasselaakkonen/ahjo/internal/config"
	"github.com/lasselaakkonen/ahjo/internal/harness"
	"github.com/lasselaakkonen/ahjo/internal/initflow"
	"github.com/lasselaakkonen/ahjo/internal/lockfile"
	"github.com/lasselaakkonen/ahjo/internal/registry"
	"github.com/lasselaakkonen/ahjo/internal/tokenstore"
	"github.com/lasselaakkonen/ahjo/internal/ttysecret"
)

// opencodeProviders is the menu of `ahjo harness login opencode`. opencode
// enables a provider by itself when its variable is set.
var opencodeProviders = []struct{ name, env string }{
	{"DeepSeek", "DEEPSEEK_API_KEY"},
	{"Moonshot/Kimi", "MOONSHOT_API_KEY"},
	{"Kimi coding", "KIMI_API_KEY"},
	{"OpenRouter", "OPENROUTER_API_KEY"},
}

// opencodeForwardEnv returns the API key variables to forward into containers,
// none while opencode is disabled, and the refused names with their reasons.
func opencodeForwardEnv(c *config.Config) (names []string, refused []harness.RefusedName) {
	enabled, _ := harness.Resolve(c.Harnesses)
	if !hasHarness(enabled, harness.Opencode) {
		return nil, nil
	}
	return harness.OpencodeEnv(c.OpencodeEnv)
}

// askAPIKeys lets the user tick the providers opencode should use and asks for
// the keys that are missing. It reports whether opencode has a key to use
// afterwards. No value is ever printed.
func (s *harnessSetup) askAPIKeys() (bool, error) {
	saved, err := tokenstore.List()
	if err != nil {
		return false, err
	}
	c, err := config.Load()
	if err != nil {
		return false, err
	}
	inUse, _ := harness.OpencodeEnv(c.OpencodeEnv)

	var envs []string
	var items []checkItem
	add := func(name, env string) {
		envs = append(envs, env)
		items = append(items, checkItem{
			label:   fmt.Sprintf("%-14s %s", name, env),
			saved:   saved[env] != "",
			checked: slices.Contains(inUse, env),
		})
	}
	for _, p := range opencodeProviders {
		add(p.name, p.env)
	}
	for _, env := range inUse { // added through "Other" earlier
		if !slices.Contains(envs, env) {
			add("Other", env)
		}
	}
	items = append(items, checkItem{label: fmt.Sprintf("%-14s %s", "Add another", "asks for the variable name")})

	fmt.Fprint(s.out, "\n  Which providers should OpenCode use? Every container gets the keys, so set spending limits on them.\n\n")
	picked, err := runChecklist(s.in, s.out, items)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	fmt.Fprintln(s.out)
	for i, it := range picked {
		switch {
		case i == len(envs):
			if it.checked {
				if err := s.askOtherKeys(saved); err != nil {
					return false, err
				}
			}
		case !it.checked:
			if items[i].checked {
				if err := stopUsingKey(envs[i]); err != nil {
					return false, err
				}
				fmt.Fprintf(s.out, "  → OpenCode no longer uses %s\n", envs[i])
			}
		case it.saved && !it.replaceKey:
			if !items[i].checked {
				if err := saveAPIKey(envs[i], ""); err != nil {
					return false, err
				}
				fmt.Fprintf(s.out, "  → using the saved %s\n", envs[i])
				if err := s.noteExportedKey(envs[i]); err != nil {
					return false, err
				}
			}
		default:
			if err := s.askAPIKey(envs[i], it.saved); err != nil {
				return false, err
			}
		}
	}
	st := s.status(harness.Opencode)
	fmt.Fprintf(s.out, "  → OpenCode: %s\n", describeHost(st))
	return st.LoggedIn, nil
}

// askOtherKeys asks for variables that aren't in the list, until an empty name.
func (s *harnessSetup) askOtherKeys(saved map[string]string) error {
	for {
		name, err := s.readAnswer("Variable name (Enter to finish):")
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if name = strings.ToUpper(name); name == "" {
			return nil
		}
		if err := harness.CheckOpencodeEnvName(name); err != nil {
			// Not echoed: a key pasted here by mistake must not show again.
			fmt.Fprintf(s.out, "  can't use that name: %v\n", err)
			continue
		}
		if err := s.askAPIKey(name, saved[name] != ""); err != nil {
			return err
		}
	}
}

// stopUsingKey takes name off opencode_env. The saved value stays: it may have
// other uses, and ticking the provider again brings it back.
func stopUsingKey(name string) error {
	release, err := lockfile.Acquire()
	if err != nil {
		return err
	}
	defer release()
	c, err := config.Load()
	if err != nil {
		return err
	}
	for _, listed := range c.OpencodeEnv { // edited by hand, it may have spaces
		if strings.TrimSpace(listed) == name {
			if err := config.SetOpencodeEnv(listed, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *harnessSetup) askAPIKey(name string, saved bool) error {
	prompt := "  " + name + " (Enter to skip): "
	if saved {
		prompt = "  " + name + " (Enter keeps the saved key): "
	}
	value, err := s.readKey(prompt)
	if errors.Is(err, ttysecret.ErrInterrupted) {
		return initflow.ErrAborted
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if value == "" && !saved {
		fmt.Fprintf(s.out, "  → skipped %s\n", name)
		return nil
	}
	if err := saveAPIKey(name, value); err != nil {
		return err
	}
	if value == "" {
		fmt.Fprintf(s.out, "  → kept the saved %s\n", name)
	} else {
		fmt.Fprintf(s.out, "  → saved %s\n", name)
	}
	return s.noteExportedKey(name)
}

// noteExportedKey warns when a variable exported on the host wins over the
// saved key.
func (s *harnessSetup) noteExportedKey(name string) error {
	stored, _, err := tokenstore.Get(name)
	if err != nil {
		return err
	}
	if note := harness.ExportedKeyNote(name, stored); note != "" {
		fmt.Fprintf(s.out, "  warn: %s\n", note)
	}
	return nil
}

// stillForwarded says what forwards a name that opencode_env may not, or
// returns "". env is the finished session environment.
func stillForwarded(name string, env, repoEnv map[string]string, global, allowed []string) string {
	if _, ok := env[name]; !ok {
		return ""
	}
	var by string
	switch {
	case slices.Contains(global, name):
		by = "forward_env in config.toml"
	case slices.Contains(allowed, name):
		by = "the names approved for this repo"
	default:
		return "ahjo itself" // the repo's GitHub token, or terminal settings
	}
	if _, ok := repoEnv[name]; ok {
		by += ", with the value from the repo's own env file"
	}
	return by
}

// opencodeKeyWarning returns a warning for launching opencode without any key
// in env, the session environment. Keys named in forward_env count too.
func opencodeKeyWarning(env map[string]string) string {
	c, err := config.Load()
	if err != nil {
		return "" // branchEnv has reported it
	}
	names, _ := opencodeForwardEnv(c)
	for k, v := range env {
		if v != "" && (slices.Contains(names, k) ||
			strings.HasSuffix(k, "_API_KEY") && harness.CheckOpencodeEnvName(k) == nil) {
			return ""
		}
	}
	return "warn: OpenCode has no API key to use; run `ahjo harness login opencode` to save one\n"
}

// saveAPIKey stores value, unless empty, and lists name in opencode_env.
func saveAPIKey(name, value string) error {
	release, err := lockfile.Acquire()
	if err != nil {
		return err
	}
	defer release()
	if value != "" {
		if err := tokenstore.Set(name, value); err != nil {
			return err
		}
	}
	return config.SetOpencodeEnv(name, true)
}

// disableAPIKeys is the part of `ahjo harness disable` for a harness that has
// keys instead of a login. It is already off in config.toml.
func (s *harnessSetup) disableAPIKeys(h harness.Harness) error {
	fmt.Fprintf(s.out, "Disabled %s. ahjo no longer forwards its API keys to containers. Sessions that are already\n"+
		"open keep them until they end, and existing containers keep %s itself.\n", h.Name, h.Name)
	deletable, shared, err := s.savedAPIKeys()
	if err != nil {
		return err
	}
	if len(shared) > 0 {
		fmt.Fprintf(s.out, "Kept, and still forwarded because forward_env or a repo's approved list names them: %s\n", strings.Join(shared, ", "))
	}
	if len(deletable) == 0 {
		return nil
	}
	names := strings.Join(deletable, ", ")
	if !s.isTTY {
		fmt.Fprintf(s.out, "Still saved on this host: %s\nRun this command on a terminal to delete them.\n", names)
		return nil
	}
	yes, err := s.confirm("Also delete the saved keys from this host ("+names+")?", false)
	if err != nil {
		return err
	}
	if !yes {
		fmt.Fprintln(s.out, "Kept them. They are used again if you re-enable "+h.Name+".")
		return nil
	}
	if err := deleteAPIKeys(deletable); err != nil {
		return err
	}
	fmt.Fprintf(s.out, "Deleted: %s\n", names)
	return nil
}

// savedAPIKeys lists the saved keys named in opencode_env: those only opencode
// uses, and those also forwarded for other reasons, which must not be deleted.
// Refused names appear in neither: they are someone else's.
func (s *harnessSetup) savedAPIKeys() (deletable, shared []string, err error) {
	c, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	saved, err := tokenstore.List()
	if err != nil {
		return nil, nil, err
	}
	reg, err := registry.Load()
	if err != nil {
		return nil, nil, err
	}
	elsewhere := slices.Clone(c.ForwardEnv)
	for i := range reg.Repos {
		elsewhere = append(elsewhere, reg.Repos[i].ApprovedForwardEnv...)
	}
	names, _ := harness.OpencodeEnv(c.OpencodeEnv)
	for _, n := range names {
		switch _, ok := saved[n]; {
		case !ok:
		case slices.ContainsFunc(elsewhere, func(e string) bool { return strings.TrimSpace(e) == n }):
			shared = append(shared, n)
		default:
			deletable = append(deletable, n)
		}
	}
	return deletable, shared, nil
}

func deleteAPIKeys(names []string) error {
	release, err := lockfile.Acquire()
	if err != nil {
		return err
	}
	defer release()
	c, err := config.Load()
	if err != nil {
		return err
	}
	for _, listed := range c.OpencodeEnv {
		n := strings.TrimSpace(listed)
		if !slices.Contains(names, n) {
			continue
		}
		if err := tokenstore.Unset(n); err != nil {
			return err
		}
		if err := config.SetOpencodeEnv(listed, false); err != nil {
			return err
		}
	}
	return nil
}
