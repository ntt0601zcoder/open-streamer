package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dvrCall is one call of fakeDVR.
type dvrCall struct {
	name     string
	from, to time.Time
	limit    int
	deadline bool // the context had a deadline
}

// fakeDVR answers every stream the fake backend holds with info, or err.
type fakeDVR struct {
	be    *fakeBackend
	mu    sync.Mutex
	info  DVRInfo
	err   error
	calls []dvrCall
}

func newFakeDVR(be *fakeBackend) *fakeDVR { return &fakeDVR{be: be} }

func (f *fakeDVR) DVR(ctx context.Context, name string, from, to time.Time, limit int) (DVRInfo, error) {
	_, deadline := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, dvrCall{name: name, from: from, to: to, limit: limit, deadline: deadline})
	info, err := f.info, f.err
	f.mu.Unlock()
	if err != nil {
		return DVRInfo{}, err
	}
	if _, ok := f.be.Get(name); !ok {
		return DVRInfo{}, ErrNotFound
	}
	return info, nil
}

func (f *fakeDVR) set(info DVRInfo, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.info, f.err, f.calls = info, err, nil
}

func (f *fakeDVR) callList() []dvrCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func ms(t time.Time) *Millis { m := MillisOf(t); return &m }

func TestDVRRoute(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	const path = "/api/v1/streams/cam/dvr"

	// No recording: the lists are [] and the absent times are left out.
	rec := e.do(http.MethodGet, path, viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"enabled":false,"attached":false,"recording":false,"size_bytes":0,"retention_hours":0,
		"max_size_mb":0,"ranges":[],"gaps":[],"truncated":false,"segments":0,"dropped":{"queue":0,"write":0,"empty":0}}`,
		rec.Body.String())
	calls := e.dvr.callList()
	require.Len(t, calls, 1)
	assert.Equal(t, dvrCall{name: "cam", limit: DefaultDVRRanges, deadline: true}, calls[0], "no window, the default limit, a bounded wait")

	// A full document: UTC with milliseconds, whatever the zone and the
	// precision of the times.
	zone := time.FixedZone("x", 7*3600)
	t0 := time.Date(2026, 12, 1, 17, 0, 0, 123456789, zone)
	e.dvr.set(DVRInfo{
		Enabled: true, Attached: true, Recording: true, SizeBytes: 4096, RetentionHours: 24, MaxSizeMB: 100,
		Oldest: ms(t0), Newest: ms(t0.Add(time.Hour)),
		Ranges: []DVRRange{
			{From: MillisOf(t0), To: MillisOf(t0.Add(10 * time.Minute))},
			{From: MillisOf(t0.Add(20 * time.Minute)), To: MillisOf(t0.Add(time.Hour))},
		},
		Gaps:      []DVRGap{{Start: MillisOf(t0.Add(10 * time.Minute)), End: MillisOf(t0.Add(20 * time.Minute))}},
		Truncated: true, Segments: 42, Dropped: DVRDropped{Queue: 1, Write: 2, Empty: 3},
		LastError: "dvr: write: no space left on device", LastErrorAt: ms(t0.Add(30 * time.Minute)),
	}, nil)
	rec = e.do(http.MethodGet, path+"?from=1764583200&to=1764590400&limit=2", viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"enabled":true,"attached":true,"recording":true,"size_bytes":4096,"retention_hours":24,
		"max_size_mb":100,"oldest":"2026-12-01T10:00:00.123Z","newest":"2026-12-01T11:00:00.123Z",
		"ranges":[{"from":"2026-12-01T10:00:00.123Z","to":"2026-12-01T10:10:00.123Z"},
		          {"from":"2026-12-01T10:20:00.123Z","to":"2026-12-01T11:00:00.123Z"}],
		"gaps":[{"start":"2026-12-01T10:10:00.123Z","end":"2026-12-01T10:20:00.123Z"}],
		"truncated":true,"segments":42,"dropped":{"queue":1,"write":2,"empty":3},
		"last_error":"dvr: write: no space left on device","last_error_at":"2026-12-01T10:30:00.123Z"}`, rec.Body.String())
	calls = e.dvr.callList()
	require.Len(t, calls, 1)
	assert.Equal(t, dvrCall{name: "cam", from: time.Unix(1764583200, 0), to: time.Unix(1764590400, 0), limit: 2, deadline: true}, calls[0])
	// The document reads back.
	var back DVRInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &back))
	assert.True(t, back.Ranges[1].To.Time().Equal(t0.Add(time.Hour).Truncate(time.Millisecond)))
	assert.Error(t, json.Unmarshal([]byte(`{"oldest":"yesterday"}`), &back))

	// The bounds of the query.
	for _, q := range []string{"limit=1", "limit=5000", "from=0", "to=253402300799", "from=5&to=6"} {
		e.dvr.set(DVRInfo{}, nil)
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, path+"?"+q, viewer...).Code, q)
	}
	for _, q := range []string{
		"limit=0", "limit=5001", "limit=x", "limit=-1", "from=abc", "to=1.5", "from=-1", "to=253402300800",
		"from=6&to=5", "from=6&to=6", "limit=1&limit=2", "now=5", "from=%zz",
	} {
		e.dvr.set(DVRInfo{}, nil)
		rec := e.do(http.MethodGet, path+"?"+q, viewer...)
		assert.Equal(t, http.StatusBadRequest, rec.Code, q)
		assert.Equal(t, codeBadRequest, errOf(t, rec).Code, q)
		assert.Empty(t, e.dvr.callList(), "%s: the recordings were asked", q)
	}

	// Unknown streams: by name, and by the backend.
	assert.Equal(t, http.StatusNotFound, e.do(http.MethodGet, "/api/v1/streams/nope/dvr", viewer...).Code)
	rec = e.do(http.MethodGet, "/api/v1/streams/Bad_Name/dvr", viewer...)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, codeNotFound, errOf(t, rec).Code)

	// A recording still opening is a 503 with Retry-After; any other error
	// is a 500 that names nothing.
	e.dvr.set(DVRInfo{}, fmt.Errorf("server: dvr: %w", context.DeadlineExceeded))
	rec = e.do(http.MethodGet, path, viewer...)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, codeUnavailable, errOf(t, rec).Code)
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))
	e.dvr.set(DVRInfo{}, errors.New("dvr: /secret/path: broken"))
	rec = e.do(http.MethodGet, path, viewer...)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "/secret/path")
	e.dvr.set(DVRInfo{}, nil)

	// Who may read: a viewer and an editor; nobody without credentials; a
	// token user (M6.4's X10) is refused.
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, path).Code)
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, path, editor...).Code)
	e.setUsers(tokenUser("backend", "cam"))
	assert.Equal(t, http.StatusForbidden, e.do(http.MethodGet, path, basic("backend", tokPass)).Code)

	// No route writes or deletes a recording.
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPost} {
		assert.Equal(t, http.StatusMethodNotAllowed, e.do(m, path, editor...).Code, m)
	}
	assert.Contains(t, Routes(), Route{http.MethodGet, pathDVR, "viewer", false})
	for _, rt := range Routes() {
		if rt.Path == pathDVR {
			assert.Equal(t, http.MethodGet, rt.Method)
		}
	}

	// Without recordings the route is a 404.
	a, err := New(Options{Backend: e.be, Users: e.users.Load, Limiter: e.lim})
	require.NoError(t, err)
	e.api = a
	e.setUsers()
	rec = e.do(http.MethodGet, path, viewer...)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestDVROpenAPI(t *testing.T) {
	doc := parseOpenAPI(t)
	ops, ok := doc.Paths[pathDVR]
	require.True(t, ok, "the OpenAPI document has no %s", pathDVR)
	require.Contains(t, ops, "get")
	assert.Len(t, ops, 1, "the route has one method")
	refs := make([]string, 0, len(ops["get"].Parameters))
	for _, p := range ops["get"].Parameters {
		refs = append(refs, p.Ref)
	}
	assert.Equal(t, []string{
		"#/components/parameters/name", "#/components/parameters/dvrFrom",
		"#/components/parameters/dvrTo", "#/components/parameters/dvrLimit",
	}, refs)
	for _, code := range []string{"200", "400", "401", "403", "404", "503"} {
		assert.Contains(t, ops["get"].Responses, code)
	}
	for _, name := range []string{"DVRInfo", "DVRRange", "DVRGap", "DVRDropped"} {
		assert.Contains(t, doc.Components.Schemas, name)
	}
	var raw struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(openAPIDoc, &raw))
	assert.Contains(t, raw.Paths[pathDVR]["get"].Description, "truncated is true: oldest is then the start of the oldest range returned")
}
