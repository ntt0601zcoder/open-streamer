package ingest

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The input asks for 16 MiB of receive buffer; the kernel gives at most net.core.rmem_max, and the reader says which.
func TestUDPReadBuffer(t *testing.T) {
	raw, err := os.ReadFile("/proc/sys/net/core/rmem_max")
	if err != nil {
		t.Skipf("net.core.rmem_max cannot be read here: %v", err)
	}
	limit, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	require.NoError(t, err)

	port := freeUDPPort(t)
	r := openUDPWith(t, port, func(addr string) { sendAll(t, addr, fixtureDatagrams(t)) })
	defer r.Close()
	st := r.Stats()
	const want = 16 << 20
	assert.Equal(t, min(want, limit), st["udp_read_buffer"])
	assert.Equal(t, limit < want, st["udp_read_buffer_low"] == 1)
}

// An SRT listener on 0.0.0.0 has the port for IPv4 alone, so an IPv6 group
// may be read on it (stream.Claim.IPv4); one on every address has it for both.
func TestUDPGroupBesideSRT(t *testing.T) {
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Skipf("no loopback interface here: %v", err)
	}
	join := func(ip string, port int) error {
		c, err := listenGroup(t.Context(), lo, &net.UDPAddr{IP: net.ParseIP(ip), Port: port})
		if err == nil {
			require.NoError(t, c.Close())
		}
		return err
	}
	if err := join("ff02::1", freeUDPPort(t)); err != nil {
		t.Skipf("no IPv6 group can be joined here: %v", err)
	}
	for _, c := range []struct {
		host, group string
		shares      bool
	}{
		{"0.0.0.0", "ff02::1", true},
		{"0.0.0.0", "239.255.12.1", false},
		{"", "ff02::1", false},
		{"", "239.255.12.1", false},
	} {
		port := freeUDPPort(t)
		ln, err := srt.Listen("srt", net.JoinHostPort(c.host, strconv.Itoa(port)), srt.DefaultConfig())
		require.NoError(t, err)
		err = join(c.group, port)
		ln.Close()
		if c.shares {
			assert.NoError(t, err, "%s beside %q", c.group, c.host)
		} else {
			assert.ErrorContains(t, err, "address already in use", "%s beside %q", c.group, c.host)
		}
	}
}
