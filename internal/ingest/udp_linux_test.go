package ingest

import (
	"os"
	"strconv"
	"strings"
	"testing"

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
