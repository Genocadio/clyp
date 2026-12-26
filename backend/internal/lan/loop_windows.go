//go:build windows

package lan

import (
	"net"
	"syscall"
)

// enableLoopback turns multicast loopback back on (net.ListenMulticastUDP turns
// it off), so this machine's own resolver and a second Clyp on it see our
// records and probes.
func enableLoopback(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
	}); err != nil {
		return err
	}
	return sockErr
}
