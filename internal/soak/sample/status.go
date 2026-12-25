package sample

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// maxBody bounds a body of the API, far above what the soaked server gives.
const maxBody = 64 << 20

// lineup lets requests start together, each on a connection of its own. A
// request that began after another had ended would take over its connection,
// so how many the server holds would hang on how fast it answers, and grow
// by one at some later heartbeat.
type lineup struct {
	missing atomic.Int32
	all     chan struct{}
}

func newLineup(n int32) *lineup {
	l := &lineup{all: make(chan struct{})}
	l.missing.Store(n)
	return l
}

// arrive counts one request in. The last lets them all go.
func (l *lineup) arrive() {
	if l.missing.Add(-1) == 0 {
		close(l.all)
	}
}

// trace has the request of ctx wait, once it holds a connection, until each
// of the lineup does. arrived is for the end of the request, which may never
// have had one.
func (l *lineup) trace(ctx context.Context) (traced context.Context, arrived func()) {
	arrived = sync.OnceFunc(l.arrive)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
		arrived()
		select {
		case <-l.all:
		case <-ctx.Done():
		}
	}}), arrived
}

// get reads a path of the API as a user, with l beside the other requests of
// a lineup. The error is its category alone.
func (s *Sampler) get(ctx context.Context, c *http.Client, path string, as soak.User, l *lineup) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.o.Timeout)
	defer cancel()
	if l != nil {
		traced, arrived := l.trace(ctx)
		defer arrived()
		ctx = traced
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.o.API+path, nil)
	if err != nil {
		return nil, fmt.Errorf("sample: read the API: %w", failed(err))
	}
	req.SetBasicAuth(as.Name, as.Password)
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sample: read the API: %w", failed(err))
	}
	defer func() { _ = resp.Body.Close() }()
	// To the end, whatever the status: the connection is kept only then.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	switch {
	case err != nil:
		err = failed(err)
	case resp.StatusCode >= 500:
		err = failServer
	case resp.StatusCode >= 400:
		err = failClient
	case resp.StatusCode != http.StatusOK || len(body) > maxBody:
		err = failOther
	}
	if err != nil {
		return nil, fmt.Errorf("sample: read the API: %w", err)
	}
	return body, nil
}

// healthz reports whether the server says that it is up.
func (s *Sampler) healthz(ctx context.Context, l *lineup) bool {
	_, err := s.get(ctx, s.o.HTTP, "/healthz", s.o.User, l)
	return err == nil
}

// statusDoc is what the soak reads of /api/v1/status.
type statusDoc struct {
	Streams []struct {
		Name        string    `json:"name"`
		State       string    `json:"state"`
		Runtime     bool      `json:"runtime"`
		Generation  uint64    `json:"generation"`
		Since       time.Time `json:"since"`
		Restarts    uint64    `json:"restarts"`
		Rebuilds    uint64    `json:"rebuilds"`
		LastError   string    `json:"last_error"`
		ActiveInput int       `json:"active_input"`
		PinnedInput int       `json:"pinned_input"`
		Switches    uint64    `json:"input_switches"`
		InputStats  []struct {
			Index       int `json:"index"`
			BitrateKbps int `json:"bitrate_kbps"`
		} `json:"input_stats"`
		Transcoder *struct {
			PID int `json:"pid"`
		} `json:"transcoder"`
		Renditions []struct {
			Label string   `json:"label"`
			FPS   *float64 `json:"fps"`
			Speed *float64 `json:"speed"`
		} `json:"renditions"`
	} `json:"streams"`
}

// status reads the state of every stream.
func (s *Sampler) status(ctx context.Context, l *lineup) ([]soak.StreamState, error) {
	body, err := s.get(ctx, s.o.HTTP, "/api/v1/status", s.o.User, l)
	if err != nil {
		return nil, err
	}
	var doc statusDoc
	if err := json.Unmarshal(body, &doc); err != nil || doc.Streams == nil {
		return nil, fmt.Errorf("sample: read the status: %w", failParse)
	}
	out := make([]soak.StreamState, 0, len(doc.Streams))
	for _, st := range doc.Streams {
		state := soak.StreamState{
			Name: st.Name, State: stateWord(st.State), Runtime: st.Runtime, Generation: st.Generation, Since: st.Since,
			Restarts: st.Restarts, Rebuilds: st.Rebuilds, Switches: st.Switches, Active: st.ActiveInput,
			LastErr: lastErrWord(st.LastError), Pinned: st.PinnedInput, InputKbps: -1,
		}
		for _, in := range st.InputStats {
			if in.Index == st.ActiveInput {
				state.InputKbps = in.BitrateKbps
			}
		}
		if st.Transcoder != nil {
			state.Transcoder, state.TranscoderPID = true, st.Transcoder.PID
		}
		for _, r := range st.Renditions {
			state.Rungs = append(state.Rungs, soak.Rung{Label: r.Label, FPS: known(r.FPS), Speed: known(r.Speed)})
		}
		out = append(out, state)
	}
	return out, nil
}

// known is a rate, or -1 for one that the status leaves out.
func known(v *float64) float64 {
	if v == nil {
		return -1
	}
	return *v
}

// stateWord is a stream's state, and "other" for a word the soak does not
// know.
func stateWord(state string) string {
	if slices.Contains([]string{"stopped", "starting", "running", "no_input", "backoff"}, state) {
		return state
	}
	return "other"
}

// lastErrWord is the category of a stream's last_error: the prefix that the
// server gives it, "other" without one, and "" for no error. The rest of the
// text may quote anything.
func lastErrWord(text string) string {
	if text == "" {
		return ""
	}
	prefix, _, _ := strings.Cut(text, ":")
	if n, ok := strings.CutPrefix(prefix, "input "); ok && strings.Trim(n, "0123456789") == "" {
		prefix = "input"
	}
	if slices.Contains([]string{"input", "inputs", "watermark", "transcoder", "thumbnailer", "pipeline", "dvr", "build"}, prefix) {
		return prefix
	}
	return "other"
}

// sessions counts the play sessions by "stream/output". No session gives an
// empty map; nil is of a failed read.
func (s *Sampler) sessions(ctx context.Context, l *lineup) (map[string]int, error) {
	body, err := s.get(ctx, s.o.HTTP, "/api/v1/sessions?direction=play&limit=10000", s.o.User, l)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Sessions []struct {
			Direction string `json:"direction"`
			Stream    string `json:"stream"`
			Output    string `json:"output"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.Sessions == nil {
		return nil, fmt.Errorf("sample: read the sessions: %w", failParse)
	}
	out := map[string]int{}
	for _, x := range doc.Sessions {
		if x.Direction == "play" {
			out[x.Stream+"/"+x.Output]++
		}
	}
	return out, nil
}
