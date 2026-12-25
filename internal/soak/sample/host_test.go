package sample_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestHostBusyLeavesOutNice(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Proc = procTree(t, nil)
	s := sample.New(o)
	take := func(cpu string) soak.Host {
		writeTree(t, o.Proc, map[string]string{"stat": cpu + "\n"})
		return s.Take(context.Background(), time.Now()).Host
	}
	require.Zero(t, take("cpu  1000 200 300 8000 400 50 50 0 100 20").CPUBusy) // nothing before it
	require.Zero(t, take("cpu  1000 700 300 8000 400 50 50 0 100 520").CPUBusy)
	require.InDelta(t, 1, take("cpu  1500 700 300 8000 400 50 50 0 600 520").CPUBusy, 0)
	require.InDelta(t, 0.25, take("cpu  1500 700 325 8050 425 50 50 0 600 520").CPUBusy, 1e-9)
	require.Zero(t, take("cpu  1500 700 325 8050 425 50 50 0 600 520").CPUBusy) // no time passed

	require.InDelta(t, 3.93, take("cpu  1500 700 325 8050 425 50 50 0 600 520").Pressure, 0)
	require.NoError(t, os.Remove(filepath.Join(o.Proc, "pressure", "cpu")))
	got := s.Take(context.Background(), time.Now())
	require.InDelta(t, -1, got.Host.Pressure, 0)
	require.Empty(t, got.ProcErr) // a kernel without the file
}

func TestHostOnAC(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	const dir = "class/power_supply/"
	for name, c := range map[string]struct {
		files map[string]string
		want  bool
	}{
		"on AC":            {map[string]string{dir + "AC/type": "Mains\n", dir + "AC/online": "1\n", dir + "BAT0/type": "Battery\n"}, true},
		"on battery":       {map[string]string{dir + "AC/type": "Mains\n", dir + "AC/online": "0\n", dir + "BAT0/type": "Battery\n"}, false},
		"no battery":       {map[string]string{dir + "AC/type": "Mains\n", dir + "AC/online": "0\n"}, true},
		"a mouse's":        {map[string]string{dir + "hid/type": "Battery\n", dir + "hid/scope": "Device\n"}, true},
		"no supply at all": {nil, true},
	} {
		o := fixtureOptions(api.URL, 5*time.Second)
		o.Sys = t.TempDir()
		writeTree(t, o.Sys, c.files)
		require.Equal(t, c.want, sample.New(o).Take(context.Background(), time.Now()).Host.OnAC, name)
	}
}
