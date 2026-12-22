package events

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rw5Types is R-W5's event list.
var rw5Types = []Type{
	"server.started", "server.stopping", "config.applied", "config.reload_failed",
	"tls.reloaded", "tls.reload_failed", "stream.created", "stream.updated",
	"stream.deleted", "stream.started", "stream.stopped", "stream.failed", "stream.restarted",
	"input.active", "input.switched", "input.failed", "transcoder.started",
	"transcoder.exited", "push.connected", "push.failed", "webhook.test",
}

// sessionTypes is M6.4's opt-in family (R-SE18), with v2.0.1's
// session.refused.
var sessionTypes = []Type{"session.started", "session.ended", "session.refused"}

// sessionRecordTypes are the kinds of the family whose data is a session
// record, documented in one shared table.
var sessionRecordTypes = []Type{"session.started", "session.ended"}

// recordingTypes is M6.2's (R-DV24).
var recordingTypes = []Type{"recording.started", "recording.stopped", "recording.dropped"}

// declaredTypes is every declared type: R-W5's, M6.4's and M6.2's.
var declaredTypes = append(append(append([]Type(nil), rw5Types...), sessionTypes...), recordingTypes...)

func TestDeclare(t *testing.T) {
	infos := Types()
	got := make([]Type, 0, len(infos))
	for _, in := range infos {
		got = append(got, in.Type)
		assert.NotEmpty(t, in.Help, in.Type)
	}
	want := append([]Type(nil), declaredTypes...)
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	assert.Equal(t, want, got)
	assert.True(t, sort.SliceIsSorted(got, func(i, j int) bool { return got[i] < got[j] }))
	assert.True(t, Known("stream.started"))
	assert.False(t, Known("stream.nope"))
	assert.Equal(t, Type("input.switched"), InputSwitched.Type())

	for _, name := range []Type{"Stream.started", "stream", "stream.", "stream..x", "a.b.c", "stream.started"} {
		assert.Panics(t, func() { Declare[None](name, "x") }, name)
		assert.Equal(t, infos, Types(), "registry changed by %q", name)
	}
	assert.Panics(t, func() { Declare[string]("test.string_data", "x") })
	assert.Equal(t, infos, Types())
	assert.Panics(t, func() { Declare[[]int]("test.slice_data", "x") })
	assert.Equal(t, infos, Types())
	assert.False(t, Known("test.string_data"))
	assert.False(t, ValidPattern("test.*"))
}

func TestPatterns(t *testing.T) {
	for _, p := range []string{"stream.started", "stream.*", "*", "webhook.test", "tls.*"} {
		assert.True(t, ValidPattern(p), p)
	}
	for _, p := range []string{"stream.nope", "nope.*", "stream.st*", "", "**", ".*", "stream", "*.started"} {
		assert.False(t, ValidPattern(p), p)
	}
	for _, in := range Types() {
		assert.Equal(t, !OptIn(in.Type), Match("*", in.Type), in.Type)
		assert.True(t, Match(string(in.Type), in.Type), in.Type)
	}
	assert.True(t, Match("input.*", "input.failed"))
	assert.False(t, Match("input.*", "stream.failed"))
	assert.True(t, Match("stream.failed", "stream.failed"))
	assert.False(t, Match("stream.failed", "stream.started"))
	assert.False(t, Match("stream.failed", "input.failed"))
}

// recorder is a Handler that keeps every event and body.
type recorder struct {
	mu     sync.Mutex
	events []Event
	bodies []string
}

func (r *recorder) handle(ev Event, body []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	r.bodies = append(r.bodies, string(body))
}

func (r *recorder) snapshot() ([]Event, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...), append([]string(nil), r.bodies...)
}

func (r *recorder) seqs() []uint64 {
	evs, _ := r.snapshot()
	out := make([]uint64, len(evs))
	for i, ev := range evs {
		out[i] = ev.Seq
	}
	return out
}

// runBus runs b until the test ends and returns a function that stops it
// and waits for Run to return.
func runBus(t *testing.T, b *Bus) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

func TestEventJSON(t *testing.T) {
	zone := time.FixedZone("ICT", 7*3600)
	at := time.Date(2026, 11, 29, 17, 0, 0, 123456789, zone)
	now := func() time.Time { return at }
	rec := &recorder{}
	b := New(Options{Server: "edge-1", Now: now, Handler: rec.handle})

	d1 := WebhookTest.Detached(b, "", Test{Target: "hook-a"})
	d2 := WebhookTest.Detached(b, "", Test{Target: "hook-a"})
	assert.Equal(t, uint64(0), d1.Seq)
	assert.Equal(t, b.boot+"-t1", d1.ID)
	assert.Equal(t, b.boot+"-t2", d2.ID)
	assert.Equal(t, "edge-1", d1.Server)
	body, err := Encode(d1)
	require.NoError(t, err)
	assert.JSONEq(t, `{"version":1,"id":"`+b.boot+`-t1","seq":0,"server":"edge-1","type":"webhook.test",`+
		`"time":"2026-11-29T10:00:00.123456789Z","data":{"target":"hook-a"}}`, string(body))

	InputSwitched.Publish(b, "cam1", Switch{From: 0, To: 1, URL: RedactURL("rtsp://u:SECRETPW@cam/main"), Reason: "manual"})
	ServerStopping.Publish(b, "", None{})
	stop := runBus(t, b)
	require.Eventually(t, func() bool { evs, _ := rec.snapshot(); return len(evs) == 2 }, 5*time.Second, time.Millisecond)
	stop()

	_, bodies := rec.snapshot()
	assert.Equal(t, `{"version":1,"id":"`+b.boot+`-1","seq":1,"server":"edge-1","type":"input.switched",`+
		`"time":"2026-11-29T10:00:00.123456789Z","stream":"cam1","data":{"from":0,"to":1,"url":"rtsp://u:xxxxx@cam/main","reason":"manual"}}`,
		bodies[0])
	assert.Equal(t, `{"version":1,"id":"`+b.boot+`-2","seq":2,"server":"edge-1","type":"server.stopping",`+
		`"time":"2026-11-29T10:00:00.123456789Z","data":{}}`, bodies[1])

	// Server "" has no "server" key.
	rec2 := &recorder{}
	b2 := New(Options{Now: now, Handler: rec2.handle})
	StreamStarted.Publish(b2, "cam1", None{})
	stop2 := runBus(t, b2)
	require.Eventually(t, func() bool { evs, _ := rec2.snapshot(); return len(evs) == 1 }, 5*time.Second, time.Millisecond)
	stop2()
	_, bodies2 := rec2.snapshot()
	assert.Equal(t, `{"version":1,"id":"`+b2.boot+`-1","seq":1,"type":"stream.started",`+
		`"time":"2026-11-29T10:00:00.123456789Z","stream":"cam1","data":{}}`, bodies2[0])

	hexRE := regexp.MustCompile(`^[0-9a-f]{16}$`)
	assert.Regexp(t, hexRE, b.boot)
	assert.Regexp(t, hexRE, b2.boot)
	assert.NotEqual(t, b.boot, b2.boot)
}

func TestDetachedEdges(t *testing.T) {
	ev := WebhookTest.Detached(nil, "", Test{Target: "x"})
	assert.Empty(t, ev.ID)
	assert.Equal(t, Version, ev.Version)
	assert.Equal(t, WebhookTest.Type(), ev.Type)
	assert.Equal(t, time.UTC, ev.Time.Location())

	b := New(Options{})
	ev = StreamStarted.Detached(b, "Bad Name", None{})
	assert.Empty(t, ev.Stream)
	ev = StreamStarted.Detached(b, "cam1", None{})
	assert.Equal(t, "cam1", ev.Stream)
}

func TestEncodeError(t *testing.T) {
	_, err := Encode(Event{Type: "stream.started", Time: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), Data: None{}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "events: encode stream.started:")

	// The bus counts an event that does not encode as dropped and never
	// hands it on.
	rec := &recorder{}
	b := New(Options{Now: func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }, Handler: rec.handle})
	StreamStarted.Publish(b, "cam1", None{})
	stop := runBus(t, b)
	stop()
	assert.Equal(t, Stats{Published: 1, Dropped: 1}, b.Stats())
	evs, _ := rec.snapshot()
	assert.Empty(t, evs)
}

var (
	urlType   = reflect.TypeFor[URL]()
	errorType = reflect.TypeFor[Error]()
	timeType  = reflect.TypeFor[time.Time]()
	jsonM     = reflect.TypeFor[json.Marshaler]()
	textM     = reflect.TypeFor[encoding.TextMarshaler]()
)

// walkData is R-W6's walker: it checks that top, a data type, holds only
// the admitted field types, and calls plain with the path of each
// events:"plain" field.
func walkData(top reflect.Type, plain func(path string)) error {
	if top.Kind() != reflect.Struct {
		return fmt.Errorf("%s: not a struct", top)
	}
	return walkType(top, top.String(), false, false, plain)
}

func walkType(t reflect.Type, path string, isPlain, elem bool, plain func(string)) error {
	switch t {
	case urlType, errorType, timeType:
		return nil
	}
	if t.Implements(jsonM) || t.Implements(textM) || reflect.PointerTo(t).Implements(jsonM) ||
		reflect.PointerTo(t).Implements(textM) {
		return fmt.Errorf("%s: %s marshals itself", path, t)
	}
	switch t.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return nil
	case reflect.Uint8:
		if elem {
			return fmt.Errorf("%s: a uint8 element", path)
		}
		return nil
	case reflect.String:
		if !isPlain {
			return fmt.Errorf("%s: an untagged string", path)
		}
		return nil
	case reflect.Slice:
		return walkType(t.Elem(), path+"[]", isPlain, true, plain)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			p := f.Tag.Get("events") == "plain"
			if p {
				plain(path + "." + f.Name)
			}
			if err := walkType(f.Type, path+"."+f.Name, p, false, plain); err != nil {
				return err
			}
		}
		return nil
	case reflect.Invalid, reflect.Uintptr, reflect.Complex64, reflect.Complex128, reflect.Array, reflect.Chan,
		reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.UnsafePointer:
		return fmt.Errorf("%s: a %s", path, t.Kind())
	}
	return fmt.Errorf("%s: a %s", path, t.Kind())
}

type marshalInt int

func (marshalInt) MarshalJSON() ([]byte, error) { return []byte(`"x"`), nil }

type textField struct{}

func (textField) MarshalText() ([]byte, error) { return []byte("x"), nil }

func TestDataFieldsSafe(t *testing.T) {
	regMu.RLock()
	entries := append([]entry(nil), registry...)
	regMu.RUnlock()
	require.Len(t, entries, len(declaredTypes))
	for _, e := range entries {
		assert.NoError(t, walkData(e.data, func(string) {}), e.typ)
	}

	type untagged struct {
		N    int
		Name string
	}
	type withMap struct{ M map[string]int }
	type withAny struct{ A any }
	type withPtr struct {
		P *string `events:"plain"`
	}
	type withBytes struct{ B []byte }
	type withArray struct{ A [4]int }
	type withMarshaler struct{ M marshalInt }
	type nested struct{ T textField }
	type withText struct{ In nested }
	cases := []struct {
		v    reflect.Type
		want string
	}{
		{reflect.TypeFor[untagged](), "events.untagged.Name: an untagged string"},
		{reflect.TypeFor[withMap](), "events.withMap.M: a map"},
		{reflect.TypeFor[withAny](), "events.withAny.A: a interface"},
		{reflect.TypeFor[withPtr](), "events.withPtr.P: a ptr"},
		{reflect.TypeFor[withBytes](), "events.withBytes.B[]: a uint8 element"},
		{reflect.TypeFor[withArray](), "events.withArray.A: a array"},
		{reflect.TypeFor[withMarshaler](), "events.withMarshaler.M: events.marshalInt marshals itself"},
		{reflect.TypeFor[withText](), "events.withText.In.T: events.textField marshals itself"},
		{reflect.TypeFor[string](), "string: not a struct"},
		{reflect.TypeFor[[]Input](), "[]events.Input: not a struct"},
	}
	for _, c := range cases {
		err := walkData(c.v, func(string) {})
		if assert.Error(t, err, c.v) {
			assert.Equal(t, c.want, err.Error())
		}
	}

	// A plain string, a plain slice of strings, nested structs and the
	// admitted types pass.
	type inner struct {
		Name string `events:"plain"`
		At   time.Time
	}
	type ok struct {
		Names []string `events:"plain"`
		In    []inner
		U     URL
		E     Error
		B     uint8
		F     float64
	}
	assert.NoError(t, walkData(reflect.TypeFor[ok](), func(string) {}))
}

func TestPlainFieldsReviewed(t *testing.T) {
	reviewed := []string{
		"server.started.Version",
		"config.applied.Source",
		"config.applied.ETag",
		"config.applied.RestartRequired",
		"tls.reloaded.Names",
		"input.switched.Reason",   // a fixed list: failover, failback, manual, edit
		"stream.created.Template", // a config template's name (R-TP10)
		"stream.deleted.Reason",   // a fixed list: idle, replaced, template_removed, limit
		"stream.restarted.Reason", // a fixed list: operator
		"stream.updated.Applied",
		"transcoder.started.Child",
		"transcoder.exited.Child",
		"push.connected.Push",
		"push.failed.Push",
		"webhook.test.Target",
		"session.started.ID",
		"session.started.Direction", // a fixed list: play, publish (R-TP15)
		"session.started.Served",
		"session.started.Output",
		"session.started.Remote", // an address: not a secret (R-SE18)
		"session.started.Country",
		"session.started.Transport",
		"session.started.TokenID", // a token's ID, never its text (R-SE18)
		"session.ended.Session.ID",
		"session.ended.Session.Direction",
		"session.ended.Session.Served",
		"session.ended.Session.Output",
		"session.ended.Session.Remote",
		"session.ended.Session.Country",
		"session.ended.Session.Transport",
		"session.ended.Session.TokenID",
		"session.ended.Reason",
		"session.refused.Served",
		"session.refused.Output",
		"session.refused.Remote", // an IP alone: not a secret (R-SE18)
		"session.refused.Country",
		"session.refused.Reason",   // a fixed list: the gate's and the policies' reasons
		"session.refused.Policy",   // a policy's code
		"recording.stopped.Reason", // a fixed list: dvr_off, stream_restarted, stream_stopped, server_stopped
		"recording.dropped.Reason", // a fixed list: queue, write
	}
	regMu.RLock()
	entries := append([]entry(nil), registry...)
	regMu.RUnlock()
	var got []string
	for _, e := range entries {
		require.NoError(t, walkData(e.data, func(path string) {
			// path is "<Go type>.<Field>..."; key it by the registered type.
			got = append(got, string(e.typ)+path[len(e.data.String()):])
		}))
	}
	assert.ElementsMatch(t, reviewed, got)
}

func TestSessionKindsAreOptIn(t *testing.T) {
	for _, typ := range sessionTypes {
		assert.False(t, Match("*", typ), typ)
		assert.True(t, Match("session.*", typ), typ)
		assert.True(t, Match(string(typ), typ), typ)
		assert.True(t, OptIn(typ), typ)
		assert.True(t, Known(typ), typ)
	}
	assert.False(t, Match("session.started", "session.ended"))
	assert.False(t, Match("session.*", "stream.started"))
	for _, typ := range rw5Types {
		assert.True(t, Match("*", typ), typ)
		assert.False(t, OptIn(typ), typ)
		assert.False(t, Match("session.*", typ), typ)
	}
	assert.False(t, OptIn("session.nope"))
	assert.False(t, OptIn("nope.nope"))
	assert.Equal(t, Type("session.started"), SessionStarted.Type())
	assert.Equal(t, Type("session.ended"), SessionEnded.Type())
	assert.Equal(t, Type("session.refused"), SessionRefused.Type())

	// ValidPattern is unchanged: the family is a family like any other.
	for _, p := range []string{"session.*", "session.started", "session.ended", "*"} {
		assert.True(t, ValidPattern(p), p)
	}
	for _, p := range []string{"session.nope", "sessions.*", "session"} {
		assert.False(t, ValidPattern(p), p)
	}

	// A family is declared one way: an opt-in kind in a plain family, or a
	// plain kind in an opt-in family, panics and changes nothing.
	infos := Types()
	assert.Panics(t, func() { DeclareOptIn[None]("stream.opted", "x") })
	assert.Panics(t, func() { Declare[None]("session.plain", "x") })
	assert.Panics(t, func() { DeclareOptIn[None]("session.started", "x") })
	assert.Panics(t, func() { DeclareOptIn[string]("optin.string_data", "x") })
	assert.Equal(t, infos, Types())
	assert.False(t, ValidPattern("optin.*"))
}

func TestSessionData(t *testing.T) {
	at := time.Date(2026, 11, 30, 1, 2, 3, 0, time.UTC)
	ev := Event{Version: Version, Type: SessionEnded.Type(), Stream: "cam", Data: SessionEnd{
		Session: Session{
			ID: "0123", Direction: "play", Served: "cam_720p", Output: "rtsp", Remote: "192.0.2.1:5000",
			Transport: "tcp", Authorized: true, TokenID: "t1", StartedAt: at,
		},
		Reason: "left", Bytes: 10, DurationMS: 1500,
	}}
	body, err := Encode(ev)
	require.NoError(t, err)
	var got struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, map[string]any{
		"id": "0123", "direction": "play", "served": "cam_720p", "output": "rtsp", "remote": "192.0.2.1:5000", "secure": false,
		"transport": "tcp", "authorized": true, "token_id": "t1", "started_at": "2026-11-30T01:02:03Z",
		"reason": "left", "bytes": 10.0, "duration_ms": 1500.0,
	}, got.Data)
}

func TestErrorsWrap(t *testing.T) {
	// ErrorOf reads through wrapping like any error.
	e := ErrorOf(fmt.Errorf("stream: run: %w", errors.New("dial rtsp://u:pw@h/s: refused")))
	assert.Equal(t, "stream: run: dial rtsp://u:xxxxx@h/s: refused", e.String())
}
