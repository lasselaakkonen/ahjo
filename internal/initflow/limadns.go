package initflow

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Inside a Lima VM, eth0 (Lima's user-mode network) gets Lima's built-in host
// resolver as its DNS server, as a static DNS= line in the unit netplan
// generates. That resolver does not cache: it answers A records with TTL 0 and
// forwards every lookup with an empty answer (AAAA for an IPv4-only name)
// to the Mac's upstream DNS. systemd-resolved asks every link's server on a
// cache miss, so each `gh` call in a container costs upstream queries. The
// vzNAT link (lima0) has the macOS DNS proxy, which caches both positive and
// negative answers, so the drop-in below takes the resolver off eth0 and
// leaves all DNS to that proxy.
const (
	limaDNSLink     = "eth0"
	limaDNSUnitName = "10-netplan-" + limaDNSLink + ".network"

	// LimaDNSUnitPath is the netplan-generated networkd unit for eth0. It is
	// root:systemd-network 0640, so reading it needs sudo.
	LimaDNSUnitPath = "/run/systemd/network/" + limaDNSUnitName
	// LimaDNSDropInDir and LimaDNSDropInPath are where the drop-in goes.
	// /etc survives reboots, while netplan rewrites /run on every boot.
	LimaDNSDropInDir  = "/etc/systemd/network/" + limaDNSUnitName + ".d"
	LimaDNSDropInPath = LimaDNSDropInDir + "/90-ahjo-no-dns.conf"
	// LimaDNSDropInBody clears the static DNS= list and, in case a later Lima
	// hands the resolver out over DHCP instead, ignores DHCP-provided DNS.
	LimaDNSDropInBody = "# managed by `ahjo init`: keep Lima's non-caching host resolver off " + limaDNSLink + "\n" +
		"[Network]\n" +
		"DNS=\n" +
		"\n" +
		"[DHCPv4]\n" +
		"UseDNS=false\n"
)

// LimaDNSState is what the drop-in decision is made from, read inside a Lima
// VM by ObserveLimaDNS.
type LimaDNSState struct {
	// Resolver is the address of Lima's host resolver (host.lima.internal).
	Resolver string
	// DropIn is the current content of LimaDNSDropInPath, "" when missing.
	DropIn string
	// UnitExists and Unit describe LimaDNSUnitPath.
	UnitExists bool
	Unit       string
	// LinkDNS is the per-link DNS servers systemd-resolved currently uses.
	LinkDNS map[string][]string
}

// ObserveLimaDNS reads the state for resolver. It only reads; the unit file
// needs sudo. Call it inside a Lima VM only.
func ObserveLimaDNS(resolver string) (LimaDNSState, error) {
	s := LimaDNSState{Resolver: resolver}
	b, err := os.ReadFile(LimaDNSDropInPath)
	if err != nil && !os.IsNotExist(err) {
		return s, err
	}
	s.DropIn = string(b)
	if _, err := os.Stat(LimaDNSUnitPath); err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return s, err
	}
	s.UnitExists = true
	unit, err := exec.Command("sudo", "cat", LimaDNSUnitPath).Output()
	if err != nil {
		return s, fmt.Errorf("sudo cat %s: %w", LimaDNSUnitPath, err)
	}
	s.Unit = string(unit)
	if s.LinkDNS, err = ResolvedLinkDNS(); err != nil {
		return s, err
	}
	return s, nil
}

// ResolvedLinkDNS returns the DNS servers systemd-resolved has per link, from
// `resolvectl dns`. It needs no privileges.
func ResolvedLinkDNS() (map[string][]string, error) {
	out, err := exec.Command("resolvectl", "dns").Output()
	if err != nil {
		return nil, fmt.Errorf("resolvectl dns: %w", err)
	}
	return parseResolvectlDNS(string(out)), nil
}

// parseResolvectlDNS is the pure parse behind ResolvedLinkDNS. Lines look like
// "Link 3 (lima0): 192.168.64.1 fe80::1"; a link with no server is present
// with an empty list. The "Global:" line and anything else are skipped.
func parseResolvectlDNS(out string) map[string][]string {
	links := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Link ")
		if !ok {
			continue
		}
		_, rest, ok = strings.Cut(rest, "(")
		if !ok {
			continue
		}
		name, servers, ok := strings.Cut(rest, "):")
		if !ok || name == "" {
			continue
		}
		links[name] = append(links[name], strings.Fields(servers)...)
	}
	return links
}

// parseNetworkUnitDNS returns the DNS= servers in the [Network] section of a
// networkd unit. As in networkd, DNS= may repeat, takes a space-separated
// list, and an empty assignment resets the list.
func parseNetworkUnitDNS(unit string) []string {
	var dns []string
	section := ""
	for _, line := range strings.Split(unit, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			section = line
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || section != "[Network]" || strings.TrimSpace(k) != "DNS" {
			continue
		}
		if v = strings.TrimSpace(v); v == "" {
			dns = nil
			continue
		}
		dns = append(dns, strings.Fields(v)...)
	}
	return dns
}

// limaDNSFallbackLink names a Lima network link other than eth0 (lima0, the
// vzNAT interface) that has a DNS server which is not the resolver, or "" when
// there is none. Only lima* links count: a server on another link may answer
// for a single domain only (incusbr0 with the Incus resolved integration), so
// it is no proof the VM keeps working DNS.
func limaDNSFallbackLink(linkDNS map[string][]string, resolver string) string {
	names := make([]string, 0, len(linkDNS))
	for name := range linkDNS {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !strings.HasPrefix(name, "lima") {
			continue
		}
		for _, server := range linkDNS[name] {
			if server != resolver {
				return name
			}
		}
	}
	return ""
}

// Decide reports whether the drop-in should be written. When it should not,
// reason says why, in the form of a step's skip reason. The drop-in is only
// written when eth0 has the resolver and another Lima link has a DNS server,
// so the VM is never left without one.
func (s LimaDNSState) Decide() (apply bool, reason string) {
	if s.DropIn == LimaDNSDropInBody {
		return false, LimaDNSDropInPath + " already in place"
	}
	if !s.UnitExists {
		return false, LimaDNSUnitPath + " not found, leaving DNS as it is"
	}
	if s.Resolver == "" || !slices.Contains(parseNetworkUnitDNS(s.Unit), s.Resolver) {
		return false, limaDNSLink + " does not use Lima's host resolver, leaving DNS as it is"
	}
	if limaDNSFallbackLink(s.LinkDNS, s.Resolver) == "" {
		return false, "no other Lima link (lima0) has a DNS server, so " + limaDNSLink + " keeps Lima's host resolver"
	}
	return true, ""
}

// LimaResolverInUse is the read-only check for `ahjo doctor`: eth0 still has
// the resolver although another Lima link could serve DNS, which is the state
// the drop-in fixes.
func LimaResolverInUse(linkDNS map[string][]string, resolver string) bool {
	return resolver != "" && slices.Contains(linkDNS[limaDNSLink], resolver) &&
		limaDNSFallbackLink(linkDNS, resolver) != ""
}
