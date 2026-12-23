package ingest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// The socket options that package syscall does not name (linux/in.h and
// linux/in6.h).
const (
	ipMulticastAll   = 49
	ipv6MulticastAll = 29 // since Linux 4.20
)

// listenGroup binds a socket to group's port and joins group on ifi, or on
// the interface the kernel chooses when ifi is nil.
//
// A Linux socket bound to a port takes every group that any socket of the
// host joined on that port, unless IP_MULTICAST_ALL is off: two inputs whose
// groups share a port would mix. It is turned off before the bind, which
// net.ListenMulticastUDP has no hook for, so that no datagram of another
// group is queued first. Binding to the group's address instead would not do:
// it does not tell one group on two interfaces apart, package net always
// binds a multicast address to the wildcard, and a link-local IPv6 group
// cannot be bound without an interface.
func listenGroup(ctx context.Context, ifi *net.Interface, group *net.UDPAddr) (*net.UDPConn, error) {
	index := 0
	if ifi != nil {
		index = ifi.Index
	}
	network, own, join := "udp6", ownGroups6, func(fd int) error { return join6(fd, group.IP, index) }
	if group.IP.To4() != nil {
		network, own, join = "udp4", ownGroups4, func(fd int) error { return join4(fd, group.IP, index) }
	}
	lc := net.ListenConfig{Control: func(_, _ string, rc syscall.RawConn) error { return onSocket(rc, own) }}
	pc, err := lc.ListenPacket(ctx, network, net.JoinHostPort(group.IP.String(), strconv.Itoa(group.Port)))
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	conn := pc.(*net.UDPConn) //nolint:forcetypeassert // ListenPacket of a udp network returns one.
	rc, err := conn.SyscallConn()
	if err == nil {
		err = onSocket(rc, join)
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("group: %w", err)
	}
	return conn, nil
}

// onSocket runs f on rc's descriptor and returns its error.
func onSocket(rc syscall.RawConn, f func(fd int) error) error {
	var err error
	if cerr := rc.Control(func(fd uintptr) { err = f(int(fd)) }); cerr != nil {
		return fmt.Errorf("control: %w", cerr)
	}
	return err
}

// ownGroups4 leaves fd only the IPv4 groups it joins itself.
func ownGroups4(fd int) error {
	return os.NewSyscallError("setsockopt IP_MULTICAST_ALL",
		syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, ipMulticastAll, 0))
}

// ownGroups6 is ownGroups4 for IPv6. A kernel before 4.20 lacks the option:
// there the socket takes the groups of the others too, as before.
func ownGroups6(fd int) error {
	err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, ipv6MulticastAll, 0)
	if errors.Is(err, syscall.ENOPROTOOPT) {
		return nil
	}
	return os.NewSyscallError("setsockopt IPV6_MULTICAST_ALL", err)
}

func join4(fd int, group net.IP, index int) error {
	mreq := &syscall.IPMreqn{Multiaddr: [4]byte(group.To4()), Ifindex: int32(index)} //nolint:gosec // an interface index is an int32.
	return os.NewSyscallError("setsockopt IP_ADD_MEMBERSHIP",
		syscall.SetsockoptIPMreqn(fd, syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, mreq))
}

func join6(fd int, group net.IP, index int) error {
	mreq := &syscall.IPv6Mreq{Multiaddr: [16]byte(group.To16()), Interface: uint32(index)} //nolint:gosec // as in join4.
	return os.NewSyscallError("setsockopt IPV6_JOIN_GROUP",
		syscall.SetsockoptIPv6Mreq(fd, syscall.IPPROTO_IPV6, syscall.IPV6_JOIN_GROUP, mreq))
}
