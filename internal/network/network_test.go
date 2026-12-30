package network

import (
	"net"
	"testing"
)

func cand(name, ip string, index int) Candidate {
	return Candidate{Interface: name, IP: net.ParseIP(ip).To4(), Index: index}
}

func TestSortPrefersPhysicalPrivateInterfaces(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   []Candidate
		want string
	}{
		{
			name: "wifi beats docker bridge",
			in: []Candidate{
				cand("docker0", "172.17.0.1", 2),
				cand("wlan0", "192.168.1.42", 3),
			},
			want: "192.168.1.42",
		},
		{
			name: "ethernet beats virtual bridge even with equal private address",
			in: []Candidate{
				cand("br-1a2b3c", "192.168.1.2", 4),
				cand("eth0", "192.168.1.3", 5),
			},
			want: "192.168.1.3",
		},
		{
			name: "private address beats public address on physical interface",
			in: []Candidate{
				cand("eth0", "203.0.113.9", 1),
				cand("wlp3s0", "10.0.0.8", 2),
			},
			want: "10.0.0.8",
		},
		{
			name: "public physical address beats private container address",
			in: []Candidate{
				cand("docker0", "172.18.0.1", 1),
				cand("ens5", "203.0.113.9", 2),
			},
			want: "203.0.113.9",
		},
		{
			name: "unknown interface beats virtual interface",
			in: []Candidate{
				cand("docker0", "172.17.0.1", 1),
				cand("usb0", "192.168.42.10", 2),
			},
			want: "192.168.42.10",
		},
		{
			name: "lower interface index wins a complete tie",
			in: []Candidate{
				cand("wlan1", "192.168.1.20", 4),
				cand("wlan0", "192.168.1.10", 3),
			},
			want: "192.168.1.10",
		},
		{
			name: "falls back to the only virtual interface available",
			in:   []Candidate{cand("docker0", "172.17.0.1", 2)},
			want: "172.17.0.1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			Sort(tt.in)
			if got := tt.in[0].String(); got != tt.want {
				t.Fatalf("best candidate = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSortIsDeterministic(t *testing.T) {
	t.Parallel()

	base := []Candidate{
		cand("wlan0", "192.168.1.10", 3),
		cand("eth0", "192.168.1.11", 2),
		cand("docker0", "172.17.0.1", 5),
		cand("enp0s3", "10.0.2.15", 1),
	}
	want := []string{"10.0.2.15", "192.168.1.11", "192.168.1.10", "172.17.0.1"}
	for range 5 {
		c := append([]Candidate(nil), base...)
		Sort(c)
		for i, w := range want {
			if c[i].String() != w {
				t.Fatalf("position %d = %s, want %s (full order %v)", i, c[i], w, c)
			}
		}
	}
}

func TestIPv4OfFiltersUnusableAddresses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		addr net.Addr
		want string
	}{
		{"private ipv4", &net.IPNet{IP: net.ParseIP("192.168.1.5"), Mask: net.CIDRMask(24, 32)}, "192.168.1.5"},
		{"ipv4-mapped ipv6", &net.IPNet{IP: net.ParseIP("::ffff:10.0.0.7"), Mask: net.CIDRMask(120, 128)}, "10.0.0.7"},
		{"loopback", &net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}, ""},
		{"link local", &net.IPNet{IP: net.ParseIP("169.254.1.2"), Mask: net.CIDRMask(16, 32)}, ""},
		{"unspecified", &net.IPAddr{IP: net.ParseIP("0.0.0.0")}, ""},
		{"multicast", &net.IPAddr{IP: net.ParseIP("224.0.0.1")}, ""},
		{"native ipv6", &net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)}, ""},
		{"public ipv6", &net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)}, ""},
		{"unexpected type", &net.TCPAddr{IP: net.ParseIP("192.168.1.5")}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := ipv4Of(tt.addr)
			if tt.want == "" {
				if got != nil {
					t.Fatalf("ipv4Of() = %v, want nil", got)
				}
				return
			}
			if got == nil || got.String() != tt.want {
				t.Fatalf("ipv4Of() = %v, want %s", got, tt.want)
			}
		})
	}
}

func TestCandidatesInvariants(t *testing.T) {
	// Uses the real network interfaces of the test machine, which may be
	// limited inside sandboxes, so only invariants are asserted.
	candidates, err := Candidates()
	if err != nil {
		t.Fatalf("Candidates() error = %v", err)
	}
	for i, c := range candidates {
		if c.IP.To4() == nil {
			t.Errorf("candidate %d (%s) is not IPv4", i, c.Interface)
		}
		if c.IP.IsLoopback() || c.IP.IsLinkLocalUnicast() || c.IP.IsUnspecified() {
			t.Errorf("candidate %d (%s %s) is not usable", i, c.Interface, c.IP)
		}
		if c.Interface == "" {
			t.Errorf("candidate %d has no interface name", i)
		}
		if i > 0 && score(candidates[i-1]) < score(c) {
			t.Errorf("candidates are not ordered by preference at index %d", i)
		}
	}
}
