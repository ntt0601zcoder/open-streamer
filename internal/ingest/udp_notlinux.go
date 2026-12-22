//go:build !linux

package ingest

import (
	"context"
	"fmt"
	"net"
)

// listenGroup binds a socket to group's port and joins group on ifi, or on
// the interface the system chooses when ifi is nil. macOS, FreeBSD and
// Windows give a socket the groups it joined itself, and no others: there is
// no IP_MULTICAST_ALL to turn off (see udp_linux.go). The other systems the
// releases are built for (OpenBSD, NetBSD, DragonFly BSD, Solaris, illumos
// and AIX) were not checked.
func listenGroup(_ context.Context, ifi *net.Interface, group *net.UDPAddr) (*net.UDPConn, error) {
	pc, err := net.ListenMulticastUDP("udp", ifi, group)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	return pc, nil
}
