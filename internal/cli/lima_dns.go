package cli

import (
	"fmt"
	"io"

	"github.com/lasselaakkonen/ahjo/internal/incus"
	"github.com/lasselaakkonen/ahjo/internal/initflow"
	"github.com/lasselaakkonen/ahjo/internal/lima"
)

// limaDNSStep takes Lima's built-in host resolver off the VM's eth0 with a
// systemd-networkd drop-in, so systemd-resolved sends DNS only to the macOS
// DNS proxy on the vzNAT link (lima0). See internal/initflow/limadns.go for
// why. Shared between `ahjo init` and `ahjo update`.
//
// It skips on a native Linux host, and inside a Lima VM unless eth0 has that
// resolver and another Lima link has a DNS server (initflow.LimaDNSState.Decide),
// so the VM is never left without DNS. Not resolving host.lima.internal is a
// skip too, not an error: the step only saves DNS queries and must not stop
// init.
func limaDNSStep() initflow.Step {
	return initflow.Step{
		Title: "Route VM DNS through the macOS DNS proxy instead of Lima's host resolver",
		Skip: func() (bool, string, error) {
			if !lima.IsGuest() {
				return true, "not inside a Lima VM", nil
			}
			resolver, err := incus.LimaHostIPv4()
			if err != nil {
				return true, "could not resolve host.lima.internal, leaving DNS as it is", nil
			}
			state, err := initflow.ObserveLimaDNS(resolver.String())
			if err != nil {
				return false, "", err
			}
			apply, reason := state.Decide()
			return !apply, reason, nil
		},
		Note: "Lima's host resolver does not cache, so repeated lookups from containers (every `gh` call) each reach your upstream DNS. " +
			"The macOS DNS proxy on the vzNAT link (lima0) caches them, and this makes it the VM's only DNS server.",
		Show: fmt.Sprintf("write %s with:\n  [Network]\n  DNS=\n  [DHCPv4]\n  UseDNS=false\nsudo networkctl reload",
			initflow.LimaDNSDropInPath),
		Action: func(out io.Writer) error {
			if err := initflow.RunShell(out, "", "sudo", "mkdir", "-p", initflow.LimaDNSDropInDir); err != nil {
				return fmt.Errorf("create %s: %w", initflow.LimaDNSDropInDir, err)
			}
			if err := initflow.RunBash(out, initflow.LimaDNSDropInBody, "sudo tee "+initflow.LimaDNSDropInPath+" >/dev/null"); err != nil {
				return fmt.Errorf("write %s: %w", initflow.LimaDNSDropInPath, err)
			}
			return initflow.RunShell(out, "", "sudo", "networkctl", "reload")
		},
	}
}
