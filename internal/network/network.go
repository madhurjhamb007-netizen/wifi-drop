// Package network discovers usable local IPv4 addresses for the Wi-Fi Drop
// server and picks the one most likely to be reachable from a phone on the
// same Wi-Fi network.
package network

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
)

// Candidate is a local IPv4 address bound to a network interface.
type Candidate struct {
	// Interface is the operating system name of the interface, e.g. "wlan0".
	Interface string
	// IP is the IPv4 address of the interface.
	IP net.IP
	// Index is the operating system interface index, used as a tie-breaker.
	Index int
}

// String returns the address in dotted-quad form.
func (c Candidate) String() string { return c.IP.String() }

// ErrNoAddress is returned when no usable local IPv4 address exists.
var ErrNoAddress = errors.New("network: no usable local IPv4 address found")

// Candidates returns every usable, non-loopback IPv4 address on this machine,
// ordered from most to least likely to be reachable from another device.
func Candidates() ([]Candidate, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("network: list interfaces: %w", err)
	}

	var out []Candidate
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			// An interface can disappear or be unreadable; skip it rather
			// than failing discovery for the remaining interfaces.
			continue
		}
		for _, addr := range addrs {
			ip := ipv4Of(addr)
			if ip == nil {
				continue
			}
			out = append(out, Candidate{Interface: iface.Name, IP: ip, Index: iface.Index})
		}
	}
	Sort(out)
	return out, nil
}

// ipv4Of extracts a usable IPv4 address from an interface address, or returns
// nil for loopback, link-local, unspecified, multicast and IPv6 addresses.
func ipv4Of(addr net.Addr) net.IP {
	var ip net.IP
	switch v := addr.(type) {
	case *net.IPNet:
		ip = v.IP
	case *net.IPAddr:
		ip = v.IP
	default:
		return nil
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return nil
	}
	if ip4.IsLoopback() || ip4.IsUnspecified() || ip4.IsLinkLocalUnicast() ||
		ip4.IsLinkLocalMulticast() || ip4.IsMulticast() {
		return nil
	}
	return ip4
}

// Sort orders candidates in place from most to least preferred: physical
// Wi-Fi/Ethernet interfaces with private addresses first, container or
// virtual interfaces last, with a deterministic tie-breaker.
func Sort(candidates []Candidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if sa, sb := score(a), score(b); sa != sb {
			return sa > sb
		}
		if a.Index != b.Index {
			return a.Index < b.Index
		}
		return a.IP.String() < b.IP.String()
	})
}

// score ranks how suitable a candidate is for phone-to-computer transfers.
// Higher is better.
func score(c Candidate) int {
	s := 0
	if c.IP != nil && c.IP.IsPrivate() {
		// RFC 1918 addresses are the typical home/office Wi-Fi case.
		s += 50
	} else {
		s += 10
	}

	name := strings.ToLower(c.Interface)
	switch {
	case isVirtual(name):
		s -= 40
	case isPhysicalFriendly(name):
		s += 30
	default:
		s += 15
	}
	return s
}

func isPhysicalFriendly(name string) bool {
	for _, prefix := range []string{
		"wl",   // Linux wireless (wlan0, wlp2s0, wlx...)
		"wifi", // macOS / BSD Wi-Fi
		"wi-fi",
		"en",  // macOS/Linux Ethernet (en0, ens3, enp0s3, eth0)
		"eth", // Linux Ethernet
		"ath", // Atheros wireless
		"ra",  // Ralink wireless (ra0)
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func isVirtual(name string) bool {
	for _, prefix := range []string{
		"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "vnic",
		"tun", "tap", "utun", "tailscale", "zt", "wg", "podman", "cni",
		"flannel", "kube", "dummy", "llw", "awdl", "lo",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
