package initflow

import (
	"maps"
	"slices"
	"testing"
)

const testLimaResolver = "192.168.5.2"

// realResolvectlDNS is `resolvectl dns` from an ahjo Lima VM (vz, vzNAT).
const realResolvectlDNS = `Global:
Link 2 (eth0): 192.168.5.2
Link 3 (lima0): 192.168.64.1 fe80::5ce9:1eff:fec6:8864
Link 4 (incusbr0):
Link 8 (veth0d3bfcc1):
`

// realEth0Unit is /run/systemd/network/10-netplan-eth0.network from the same VM.
const realEth0Unit = `[Match]
PermanentMACAddress=52:55:55:fa:0e:74
Name=eth0

[Network]
DHCP=ipv4
LinkLocalAddressing=ipv6
DNS=192.168.5.2

[DHCP]
ClientIdentifier=mac
RouteMetric=200
UseMTU=true
`

func TestParseResolvectlDNS(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want map[string][]string
	}{
		{
			name: "lima vm",
			in:   realResolvectlDNS,
			want: map[string][]string{
				"eth0":         {"192.168.5.2"},
				"lima0":        {"192.168.64.1", "fe80::5ce9:1eff:fec6:8864"},
				"incusbr0":     nil,
				"veth0d3bfcc1": nil,
			},
		},
		{
			name: "global servers are not a link",
			in:   "Global: 1.1.1.1 8.8.8.8\nLink 2 (enp3s0): 192.168.1.1\n",
			want: map[string][]string{"enp3s0": {"192.168.1.1"}},
		},
		{
			name: "empty and junk",
			in:   "\nFailed to something\nLink 2 eth0: 1.1.1.1\nLink 3 (): 1.1.1.1\n",
			want: map[string][]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseResolvectlDNS(tt.in)
			if !maps.EqualFunc(got, tt.want, slices.Equal[[]string]) {
				t.Errorf("parseResolvectlDNS() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseNetworkUnitDNS(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "netplan eth0 unit", in: realEth0Unit, want: []string{"192.168.5.2"}},
		{name: "no DNS line", in: "[Match]\nName=eth0\n[Network]\nDHCP=ipv4\n", want: nil},
		{
			name: "repeated and space separated",
			in:   "[Network]\nDNS=1.1.1.1 8.8.8.8\nDNS = 9.9.9.9\n",
			want: []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"},
		},
		{name: "empty assignment resets", in: "[Network]\nDNS=192.168.5.2\nDNS=\n", want: nil},
		{name: "other sections and comments ignored", in: "#DNS=1.1.1.1\n[DHCPv4]\nDNS=2.2.2.2\n[Network]\n; DNS=3.3.3.3\nDNSSEC=no\n", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseNetworkUnitDNS(tt.in); !slices.Equal(got, tt.want) {
				t.Errorf("parseNetworkUnitDNS() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLimaDNSDecide(t *testing.T) {
	real := parseResolvectlDNS(realResolvectlDNS)
	tests := []struct {
		name      string
		state     LimaDNSState
		wantApply bool
	}{
		{
			name:      "lima vm with vzNAT",
			state:     LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: realEth0Unit, LinkDNS: real},
			wantApply: true,
		},
		{
			name: "drop-in already in place",
			state: LimaDNSState{Resolver: testLimaResolver, DropIn: LimaDNSDropInBody, UnitExists: true, Unit: realEth0Unit,
				LinkDNS: map[string][]string{"eth0": nil, "lima0": {"192.168.64.1"}}},
		},
		{
			name: "stale drop-in is rewritten",
			state: LimaDNSState{Resolver: testLimaResolver, DropIn: "[Network]\nDNS=\n", UnitExists: true, Unit: realEth0Unit,
				LinkDNS: real},
			wantApply: true,
		},
		{
			name:  "no eth0 unit",
			state: LimaDNSState{Resolver: testLimaResolver, LinkDNS: real},
		},
		{
			name: "eth0 has some other DNS server",
			state: LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: "[Network]\nDNS=192.168.5.3\n",
				LinkDNS: real},
		},
		{
			name:  "resolver unknown",
			state: LimaDNSState{UnitExists: true, Unit: realEth0Unit, LinkDNS: real},
		},
		{
			name: "eth0 is the only link with DNS",
			state: LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: realEth0Unit,
				LinkDNS: map[string][]string{"eth0": {testLimaResolver}, "incusbr0": nil}},
		},
		{
			name: "lima0 present without DNS",
			state: LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: realEth0Unit,
				LinkDNS: map[string][]string{"eth0": {testLimaResolver}, "lima0": nil}},
		},
		{
			name: "lima0 only has the resolver itself",
			state: LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: realEth0Unit,
				LinkDNS: map[string][]string{"eth0": {testLimaResolver}, "lima0": {testLimaResolver}}},
		},
		{
			name: "DNS on a non-Lima link does not count",
			state: LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: realEth0Unit,
				LinkDNS: map[string][]string{"eth0": {testLimaResolver}, "incusbr0": {"10.20.30.1"}}},
		},
		{
			name:  "resolvectl output missing",
			state: LimaDNSState{Resolver: testLimaResolver, UnitExists: true, Unit: realEth0Unit},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			apply, reason := tt.state.Decide()
			if apply != tt.wantApply {
				t.Errorf("Decide() apply = %v (reason %q), want %v", apply, reason, tt.wantApply)
			}
			if (reason == "") != apply {
				t.Errorf("Decide() = %v with reason %q; want a reason exactly when not applying", apply, reason)
			}
		})
	}
}

func TestLimaResolverInUse(t *testing.T) {
	tests := []struct {
		name     string
		linkDNS  map[string][]string
		resolver string
		want     bool
	}{
		{name: "before the drop-in", linkDNS: parseResolvectlDNS(realResolvectlDNS), resolver: testLimaResolver, want: true},
		{
			name:     "after the drop-in",
			linkDNS:  map[string][]string{"eth0": nil, "lima0": {"192.168.64.1"}},
			resolver: testLimaResolver,
		},
		{name: "no vzNAT link", linkDNS: map[string][]string{"eth0": {testLimaResolver}}, resolver: testLimaResolver},
		{name: "resolver unknown", linkDNS: parseResolvectlDNS(realResolvectlDNS)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LimaResolverInUse(tt.linkDNS, tt.resolver); got != tt.want {
				t.Errorf("LimaResolverInUse() = %v, want %v", got, tt.want)
			}
		})
	}
}
