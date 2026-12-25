package sample_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestUserUnit(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	for user, want := range map[bool][]string{
		false: {"systemctl", "show", "openstreamer", "-p", "MainPID", "-p", "NRestarts"},
		true:  {"systemctl", "--user", "show", "openstreamer", "-p", "MainPID", "-p", "NRestarts"},
	} {
		ex := &fakeExec{}
		o := fixtureOptions(api.URL, 5*time.Second)
		o.UserUnit, o.Exec = user, ex.run
		s := sample.New(o)
		s.Take(context.Background(), time.Now())
		require.Equal(t, [][]string{want}, ex.calls("systemctl"))
		require.Equal(t, user, hasArgs(ex.calls("journalctl")[0], "--user"))
		s.Scan(context.Background())
		require.Equal(t, user, hasArgs(ex.calls("journalctl")[1], "--user"))
	}
}

func TestNVENCSessions(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	for out, want := range map[string]int{"0\n": 0, "2\n": 2, "1\n2\n": 3, "": -1, "[N/A]\n": -1} {
		o := fixtureOptions(api.URL, 5*time.Second)
		o.Exec = (&fakeExec{prints: map[string]string{"nvidia-smi": out}}).run
		require.Equal(t, want, sample.New(o).Take(context.Background(), time.Now()).NVENC, out)
	}
}
