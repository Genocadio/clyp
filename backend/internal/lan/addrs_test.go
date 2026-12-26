package lan

import (
	"net"
	"net/netip"
	"reflect"
	"testing"
)

func TestFilterAddressesKeepsPrivateLANOnly(t *testing.T) {
	up := net.FlagUp | net.FlagBroadcast | net.FlagMulticast
	got := filterAddresses([]interfaceAddrs{
		{name: "lo0", flags: net.FlagUp | net.FlagLoopback, addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}},
		{name: "en0", flags: up, addrs: []netip.Prefix{
			netip.MustParsePrefix("192.168.1.23/24"),
			netip.MustParsePrefix("fe80::1/64"),
			netip.MustParsePrefix("8.8.8.8/24"),
		}},
		{name: "en1", flags: 0, addrs: []netip.Prefix{netip.MustParsePrefix("10.1.0.2/16")}},
		{name: "docker0", flags: up, addrs: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}},
		{name: "utun3", flags: up | net.FlagPointToPoint, addrs: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/24")}},
		{name: "bridge100", flags: up, addrs: []netip.Prefix{netip.MustParsePrefix("192.168.2.1/24")}},
	})
	want := []Address{
		{Interface: "bridge100", Prefix: netip.MustParsePrefix("192.168.2.1/24")},
		{Interface: "en0", Prefix: netip.MustParsePrefix("192.168.1.23/24")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestURLs(t *testing.T) {
	addrs := []Address{
		{Interface: "en0", Prefix: netip.MustParsePrefix("192.168.1.23/24")},
		{Interface: "en1", Prefix: netip.MustParsePrefix("10.0.0.5/8")},
	}
	cases := []struct {
		listen, scheme, base string
		want                 []string
	}{
		{":8080", "http", "", []string{"http://192.168.1.23:8080/", "http://10.0.0.5:8080/"}},
		{"0.0.0.0:443", "https", "/clyp", []string{"https://192.168.1.23/clyp/", "https://10.0.0.5/clyp/"}},
		{"10.0.0.5:8080", "http", "", []string{"http://10.0.0.5:8080/"}},
		{"127.0.0.1:8080", "http", "", nil},
		{"localhost:8080", "http", "", nil},
		{"bad", "http", "", nil},
	}
	for _, tc := range cases {
		if got := URLs(tc.listen, tc.scheme, tc.base, addrs); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("URLs(%q) = %v, want %v", tc.listen, got, tc.want)
		}
	}
	if got := URLs(":8080", "http", "", nil); got != nil {
		t.Errorf("no addresses: got %v", got)
	}
}

func TestPreferPrimaryMovesDefaultRouteFirst(t *testing.T) {
	bridge := Address{Interface: "bridge100", Prefix: netip.MustParsePrefix("192.168.139.3/24")}
	wifi := Address{Interface: "en0", Prefix: netip.MustParsePrefix("192.168.1.82/24")}
	got := preferPrimary([]Address{bridge, wifi}, netip.MustParseAddr("192.168.1.82"))
	if !reflect.DeepEqual(got, []Address{wifi, bridge}) {
		t.Fatalf("got %+v", got)
	}
	// Behind a VPN the default route is the tunnel: physical interfaces still win.
	if got := preferPrimary([]Address{bridge, wifi}, netip.MustParseAddr("172.16.0.2")); !reflect.DeepEqual(got, []Address{wifi, bridge}) {
		t.Fatalf("VPN default route: got %+v", got)
	}
	other := Address{Interface: "bridge101", Prefix: netip.MustParsePrefix("10.211.55.2/24")}
	if got := preferPrimary([]Address{bridge, other}, netip.Addr{}); !reflect.DeepEqual(got, []Address{bridge, other}) {
		t.Fatalf("equal rank must keep the order, got %+v", got)
	}
}
