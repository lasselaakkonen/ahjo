// Package config loads the global ahjo settings from ~/.ahjo/config.toml.
// Defaults are applied for missing fields; the file is optional.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"

	"github.com/BurntSushi/toml"

	"github.com/lasselaakkonen/ahjo/internal/paths"
)

const Version = 1

// Config controls the parts of ahjo behavior the user might tweak globally.
//
// The same struct is loaded by both the Mac-side shim and the in-VM Linux
// ahjo, but each reads its own physical ~/.ahjo/config.toml. Platform-only
// fields live under a namespaced section ([mac], [linux]) so a reader can
// see at a glance which side a field applies to.
type Config struct {
	Version    int              `toml:"version"`
	ForwardEnv []string         `toml:"forward_env"` // unioned with binary defaults plus the per-repo customizations.ahjo.forward_env names approved in the registry
	PortRange  Range            `toml:"port_range"`
	AutoExpose AutoExposeConfig `toml:"auto_expose"`
	// ForwardSSHAgent controls whether the host ssh-agent socket is proxied
	// into a repo's containers. Three states:
	//   nil   = auto: forward unless an HTTPS GitHub origin is already covered
	//           by a per-repo PAT (that repo's git uses the token, so the agent
	//           is pure attack surface — see docs/CONTAINER-ISOLATION.md).
	//   true  = always forward (e.g. you sign commits over SSH, push `git@`
	//           submodules/other remotes, or hit repos the PAT isn't scoped to).
	//   false = never forward.
	// A *bool so an absent key stays nil (distinct from an explicit false);
	// Load() must NOT force a default here.
	ForwardSSHAgent *bool     `toml:"forward_ssh_agent"`
	Mac             MacConfig `toml:"mac"` // host-only; ignored in the VM
	// Network holds container network-egress policy. Global-only on purpose:
	// it is deliberately NOT readable from a repo's devcontainer.json, because
	// that file is controlled by the untrusted repo and could otherwise punch
	// holes in the firewall. Changes only take effect on the next `ahjo update`.
	Network NetworkConfig `toml:"network"`
	// Harnesses lists the enabled coding agents by harness.ID, e.g.
	// ["claude", "codex"]. Resolve it with harness.Resolve: Claude is always
	// enabled, and an absent list means Claude only. In-VM/host side only.
	Harnesses []string `toml:"harnesses,omitempty"`
	// OpencodeEnv names the variables holding opencode's provider API keys,
	// forwarded into every container while opencode is enabled. Names only: the
	// values live in ~/.ahjo/.env. Filter it with harness.OpencodeEnv, which
	// refuses names that would affect the other agents.
	OpencodeEnv []string `toml:"opencode_env,omitempty"`
}

// NetworkConfig is the [network] section of config.toml.
type NetworkConfig struct {
	// AllowCIDRs lists private IPv4 ranges containers may reach, e.g.
	// ["10.1.0.0/16"]. Each entry must be an IPv4 prefix of /8 or longer; wider
	// ranges (0.0.0.0/0 and friends) would defeat the firewall. Default empty.
	AllowCIDRs []string `toml:"allow_cidrs"`
}

// minAllowCIDRBits is the shortest prefix accepted in network.allow_cidrs.
const minAllowCIDRBits = 8

func (n NetworkConfig) validate() error {
	for _, s := range n.AllowCIDRs {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("network.allow_cidrs: invalid CIDR %q: %w", s, err)
		}
		if !p.Addr().Is4() {
			return fmt.Errorf("network.allow_cidrs: %q is not an IPv4 CIDR", s)
		}
		if p.Bits() < minAllowCIDRBits {
			return fmt.Errorf("network.allow_cidrs: %q is too wide (prefix must be /%d or longer)", s, minAllowCIDRBits)
		}
	}
	return nil
}

type Range struct {
	Min int `toml:"min"`
	Max int `toml:"max"`
}

// AutoExposeConfig controls automatic exposure of container loopback ports
// to the host. Reconciled from `ss -tlnH` inside the container on `ahjo shell`
// and `ahjo expose --sync`.
//
// Enabled is a *bool so a per-repo `customizations.ahjo.auto_expose` block
// in ahjocontainer.json can distinguish "unset" from "explicitly disabled"
// when overriding the global default.
type AutoExposeConfig struct {
	Enabled *bool `toml:"enabled"`
	MinPort int   `toml:"min_port"`
}

const DefaultAutoExposeMinPort = 3000

// MacConfig holds settings only consumed by the Mac-side shim.
type MacConfig struct {
	// SSHAuthSock pins which agent socket on the host gets forwarded into
	// the VM. Set by `ahjo init` after detecting the user's real agent
	// (e.g. 1Password). Empty means "fall back to whatever $SSH_AUTH_SOCK
	// is in the shell that invoked ahjo".
	SSHAuthSock string `toml:"ssh_auth_sock"`
}

func defaults() *Config {
	enabled := true
	return &Config{
		Version:    Version,
		ForwardEnv: []string{"CLAUDE_CODE_OAUTH_TOKEN", "GH_TOKEN"},
		PortRange:  Range{Min: 10000, Max: 10999},
		AutoExpose: AutoExposeConfig{Enabled: &enabled, MinPort: DefaultAutoExposeMinPort},
	}
}

func Load() (*Config, error) {
	c := defaults()
	b, err := os.ReadFile(paths.ConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err := toml.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if c.Version == 0 {
		c.Version = Version
	}
	if c.Version != Version {
		return nil, fmt.Errorf("config version %d unsupported (binary expects %d)", c.Version, Version)
	}
	if len(c.ForwardEnv) == 0 {
		c.ForwardEnv = defaults().ForwardEnv
	} else {
		// Union with binary defaults so existing users picked up GH_TOKEN
		// (and any future addition) without hand-editing config.toml. Order
		// preserves the user's entries first; defaults are appended.
		present := map[string]bool{}
		for _, k := range c.ForwardEnv {
			present[k] = true
		}
		for _, k := range defaults().ForwardEnv {
			if !present[k] {
				c.ForwardEnv = append(c.ForwardEnv, k)
			}
		}
	}
	if c.PortRange.Min == 0 && c.PortRange.Max == 0 {
		c.PortRange = defaults().PortRange
	}
	if c.AutoExpose.Enabled == nil {
		c.AutoExpose.Enabled = defaults().AutoExpose.Enabled
	}
	if c.AutoExpose.MinPort == 0 {
		c.AutoExpose.MinPort = DefaultAutoExposeMinPort
	}
	if err := c.Network.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Save writes c atomically to ~/.ahjo/config.toml (tempfile + rename).
func (c *Config) Save() error {
	c.Version = Version
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return writeConfig(buf.Bytes())
}

func writeConfig(b []byte) error {
	if err := paths.EnsureSkeleton(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(paths.AhjoDir(), "config-*.toml.tmp")
	if err != nil {
		return fmt.Errorf("tempfile: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), paths.ConfigPath())
}

// SaveMacSSHAuthSock loads the current config, sets [mac].ssh_auth_sock,
// and writes the file back. Other sections are preserved.
func SaveMacSSHAuthSock(sock string) error {
	c, err := Load()
	if err != nil {
		return err
	}
	c.Mac.SSHAuthSock = sock
	return c.Save()
}
