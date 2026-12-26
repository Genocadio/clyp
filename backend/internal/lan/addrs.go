// Package lan makes a local-mode server easy to reach from other devices on
// the same network: it finds the machine's LAN addresses, prints them with a
// QR code, answers mDNS queries for <name>.local, and can mint a self-signed
// certificate for HTTPS on the LAN. Nothing here runs in cloud mode.
package lan

import (
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Address is one usable LAN address of this machine.
type Address struct {
	Interface string
	Prefix    netip.Prefix // address with its subnet
}

// IP returns the address itself.
func (a Address) IP() netip.Addr { return a.Prefix.Addr() }

// Virtual and container interfaces carry addresses other devices cannot reach.
var skippedInterfacePrefixes = []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "cni", "flannel", "lxc", "lxd", "podman", "utun", "tun", "tap", "wg", "zt"}

type interfaceAddrs struct {
	name  string
	flags net.Flags
	addrs []netip.Prefix
}

// Addresses lists this machine's private IPv4 LAN addresses (RFC 1918),
// skipping loopback, point-to-point (VPN) and container interfaces.
func Addresses() ([]Address, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	list := make([]interfaceAddrs, 0, len(interfaces))
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		entry := interfaceAddrs{name: iface.Name, flags: iface.Flags}
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok {
				ip, ok := netip.AddrFromSlice(ipNet.IP)
				if !ok {
					continue
				}
				ones, _ := ipNet.Mask.Size()
				entry.addrs = append(entry.addrs, netip.PrefixFrom(ip.Unmap(), ones))
			}
		}
		list = append(list, entry)
	}
	return preferPrimary(filterAddresses(list), primaryAddress()), nil
}

// primaryAddress is the local address of the default route: the one other
// devices on the Wi-Fi most likely share a subnet with. Connecting a UDP socket
// only picks a route; no packet is sent.
func primaryAddress() netip.Addr {
	conn, err := net.Dial("udp4", "192.0.2.1:9") // TEST-NET-1, never contacted
	if err != nil {
		return netip.Addr{}
	}
	defer conn.Close()
	if udp, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		if ip, ok := netip.AddrFromSlice(udp.IP); ok {
			return ip.Unmap()
		}
	}
	return netip.Addr{}
}

// preferPrimary orders addresses so the printed QR code points at the most
// likely reachable one: the default-route address, then physical Wi-Fi or
// Ethernet interfaces, then everything else (bridges for virtual machines or
// internet sharing). With a VPN the default route is the tunnel, which is
// already filtered out, so the interface type decides.
func preferPrimary(addrs []Address, primary netip.Addr) []Address {
	rank := func(addr Address) int {
		if primary.IsValid() && addr.IP() == primary {
			return 0
		}
		if physicalInterface(addr.Interface) {
			return 1
		}
		return 2
	}
	out := slices.Clone(addrs)
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

func physicalInterface(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range []string{"en", "eth", "wl", "wifi", "wi-fi", "ethernet"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func filterAddresses(interfaces []interfaceAddrs) []Address {
	var out []Address
	for _, iface := range interfaces {
		if iface.flags&net.FlagUp == 0 || iface.flags&net.FlagLoopback != 0 || iface.flags&net.FlagPointToPoint != 0 {
			continue
		}
		if skippedInterface(iface.name) {
			continue
		}
		for _, prefix := range iface.addrs {
			ip := prefix.Addr()
			if ip.Is4() && ip.IsPrivate() {
				out = append(out, Address{Interface: iface.name, Prefix: prefix})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Interface != out[j].Interface {
			return out[i].Interface < out[j].Interface
		}
		return out[i].IP().Less(out[j].IP())
	})
	return out
}

func skippedInterface(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range skippedInterfacePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// ListenPort returns the port of a listen address such as ":8080".
func ListenPort(listenAddr string) (int, bool) {
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return 0, false
	}
	value, err := strconv.Atoi(port)
	if err != nil || value <= 0 || value > 65535 {
		return 0, false
	}
	return value, true
}

// Reachable reports whether a server listening on listenAddr accepts
// connections from other devices: it must bind all interfaces or a LAN address.
func Reachable(listenAddr string, addrs []Address) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return false
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		return len(addrs) > 0
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if addr.IP() == ip.Unmap() {
			return true
		}
	}
	return false
}

// URLs returns the base URLs other devices can open, one per LAN address (or
// only the bound address when the server listens on a single one).
func URLs(listenAddr, scheme, basePath string, addrs []Address) []string {
	if !Reachable(listenAddr, addrs) {
		return nil
	}
	port, ok := ListenPort(listenAddr)
	if !ok {
		return nil
	}
	host, _, _ := net.SplitHostPort(listenAddr)
	var urls []string
	for _, addr := range addrs {
		if host != "" && host != "0.0.0.0" && host != "::" && addr.IP().String() != host {
			continue
		}
		urls = append(urls, BaseURL(scheme, addr.IP().String(), port, basePath))
	}
	return urls
}

// BaseURL builds scheme://host[:port]/basePath/, leaving out a default port.
func BaseURL(scheme, host string, port int, basePath string) string {
	hostPort := host
	if !(scheme == "http" && port == 80) && !(scheme == "https" && port == 443) {
		hostPort = net.JoinHostPort(host, strconv.Itoa(port))
	}
	path := "/" + strings.Trim(basePath, "/")
	if path != "/" {
		path += "/"
	}
	return scheme + "://" + hostPort + path
}
