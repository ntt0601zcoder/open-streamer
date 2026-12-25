package stream

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// RuntimeInfo is one runtime stream: a stream an auto-publish made from a
// template, which exists in memory only (R-TP10).
type RuntimeInfo struct {
	Name     string    `json:"name"`
	Template string    `json:"template"`
	Since    time.Time `json:"since"`
	// Seq is the stream's creation number: it grows with every
	// StartRuntime, is never reused, and is what Env.OnRuntimeEnd passes,
	// so an end can be told from a newer stream of the same name. It is
	// not in the API's runtime list (R-TP16).
	Seq uint64 `json:"-"`
}

// The refusals of StartRuntime.
var (
	ErrNameTaken    = errors.New("stream: the name is taken")
	ErrNoTemplate   = errors.New("stream: no such template, or it takes no publish")
	ErrRuntimeLimit = errors.New("stream: runtime stream limit")
)

// Runtime end reasons.
const (
	EndIdle            = "idle"             // its publish slot was idle (StopRuntime by autopublish)
	EndReplaced        = "replaced"         // a configured stream took its name
	EndTemplateRemoved = "template_removed" // its template is gone, takes no publish, or the stream cannot run under it
	EndLimit           = "limit"            // the set is over spec.MaxStreams: the newest runtime streams end
)

// ended is one runtime stream that left the set, for Env.OnRuntimeEnd.
type ended struct {
	name, template, reason string
	seq                    uint64
}

// runtimeEnded calls Env.OnRuntimeEnd for each of ends, in order. edit is
// not held.
func (m *Manager) runtimeEnded(ends []ended) {
	if m.env.OnRuntimeEnd == nil {
		return
	}
	for _, e := range ends {
		m.env.OnRuntimeEnd(e.name, e.template, e.reason, e.seq)
	}
}

// resolveIn returns raw as it runs under the templates tmpls: a copy of
// its own in which its template's units fill the ones it leaves out
// (spec.Resolve), Outputs never nil. A template tmpls lacks gives nothing
// (config refuses such a name).
func resolveIn(raw spec.Stream, tmpls map[string]spec.Template) spec.Stream {
	var t *spec.Template
	if raw.Template != "" {
		if tm, ok := tmpls[raw.Template]; ok {
			t = &tm
		}
	}
	return cloneSpec(spec.Resolve(raw, t))
}

// templateMap returns list by name, each a copy of its own.
func templateMap(list []spec.Template) map[string]spec.Template {
	out := make(map[string]spec.Template, len(list))
	for _, t := range list {
		out[t.Name] = cloneTemplate(t)
	}
	return out
}

// cloneTemplate returns a deep copy of t: its units are copied through
// spec.Resolve, which shares nothing with the template it reads.
func cloneTemplate(t spec.Template) spec.Template {
	c := t
	c.Prefixes = slices.Clone(t.Prefixes)
	u := spec.Resolve(spec.Stream{}, &t)
	c.Inputs, c.Layout, c.AudioLanguage = u.Inputs, u.Layout, u.AudioLanguage
	c.Transcode, c.Thumbnail, c.DVR = u.Transcode, u.Thumbnail, u.DVR
	c.Live, c.PlaybackPolicy = u.Live, u.PlaybackPolicy
	if t.Outputs != nil {
		c.Outputs = u.Outputs
	}
	return c
}

// dropRuntime makes st end its runtime stream for reason.
func dropRuntime(st *step, reason string) {
	st.act, st.applied, st.end = actDrop, appliedDeleted, reason
}

// planRuntime fills the step of a runtime stream whose name no configured
// stream of the edit takes: it ends (EndTemplateRemoved) when its template
// is gone, has no prefixes or gives no publish:// input; otherwise it is
// re-resolved and classified as a running configured stream is (R-TP6).
func planRuntime(st *step, tmpls map[string]spec.Template) {
	old := st.old
	st.runtime, st.raw = true, old.raw
	t, ok := tmpls[old.raw.Template]
	if !ok || !t.AcceptsPublish() {
		dropRuntime(st, EndTemplateRemoved)
		return
	}
	st.sp = resolveIn(old.raw, tmpls)
	if !st.sp.Publishes() {
		dropRuntime(st, EndTemplateRemoved)
		return
	}
	if c := spec.Diff(old.sp, st.sp); c == spec.ChangeNone {
		st.act, st.applied = actKeep, appliedUnchanged
	} else {
		st.act, st.applied = actSubmit, appliedOf(c)
	}
}

// planRuntimeLast judges the runtime streams that stay, the steps rts, in
// name order, after every configured stream of the edit: one that cannot
// run beside them ends (EndTemplateRemoved). Then, while the configured
// streams of the edit (configured, disabled ones included) and the runtime
// ones that stay are more than spec.MaxStreams, the newest runtime stream
// ends (EndLimit). So no runtime stream fails an edit. edit is held.
func (m *Manager) planRuntimeLast(steps []step, rts []int, configured int, mounts vod.Mounts, lis Listeners, held []Claim, running map[string]spec.Stream) {
	var kept []int
	for _, i := range rts {
		st := &steps[i]
		running[st.name] = st.sp
		if errs := m.judge(st.sp, mounts, lis, held, running); len(errs) > 0 {
			delete(running, st.name)
			dropRuntime(st, EndTemplateRemoved)
			continue
		}
		held = append(held, claimsOf(st.sp)...)
		kept = append(kept, i)
	}
	if over := configured + len(kept) - spec.MaxStreams; over > 0 {
		slices.SortFunc(kept, func(a, b int) int { return cmp.Compare(steps[b].old.seq, steps[a].old.seq) })
		for _, i := range kept[:over] {
			dropRuntime(&steps[i], EndLimit)
		}
	}
}

// CloseRuntime makes every later StartRuntime fail with ErrClosed. It
// takes edit, so a StartRuntime under way has returned, its
// stream.created published, when it returns: the server calls it before
// it says server.stopping, so that no runtime stream is made after that.
// The runtime streams that run are left to the stop.
func (m *Manager) CloseRuntime() {
	m.edit.Lock()
	m.noRuntime = true
	m.edit.Unlock()
}

// StartRuntime makes and starts the runtime stream name of the template:
// raw {Name: name, Template: template}, resolved against the template in
// force (R-TP10). It is judged as an edit is, against the server's claims
// and the running streams, and publishes stream.created{runtime,
// template} before its supervisor starts. It refuses, changing nothing:
// a name the set holds (ErrNameTaken), a template that is not in force,
// has no prefixes or gives no publish:// input (ErrNoTemplate), a set that
// holds spec.MaxStreams streams or a template that has max_streams
// runtime streams (ErrRuntimeLimit), a stream that cannot run (ErrInvalid,
// ErrConflict), and a closed manager or one past CloseRuntime (ErrClosed).
func (m *Manager) StartRuntime(name, template string) error {
	m.edit.Lock()
	defer m.edit.Unlock()
	if m.closed || m.noRuntime {
		return ErrClosed
	}
	cur := *m.streams.Load()
	if _, ok := cur[name]; ok {
		return ErrNameTaken
	}
	tmpls := *m.templates.Load()
	t, ok := tmpls[template]
	if !ok || !t.AcceptsPublish() {
		return ErrNoTemplate
	}
	raw := spec.Stream{Name: name, Template: template}
	sp := resolveIn(raw, tmpls)
	if !sp.Publishes() {
		return ErrNoTemplate
	}
	if len(cur) >= spec.MaxStreams || t.MaxStreams > 0 && runtimeOf(cur, template) >= t.MaxStreams {
		return ErrRuntimeLimit
	}
	if err := sp.Validate(); err != nil {
		return invalid(name, err)
	}
	held := slices.Clone(m.lis.Reserved)
	running := map[string]spec.Stream{name: sp}
	for n, e := range cur {
		if e.sup != nil {
			held = append(held, claimsOf(e.sp)...)
			running[n] = e.sp
		}
	}
	if errs := m.judge(sp, m.VOD(), m.lis, held, running); len(errs) > 0 {
		return joined(errs)
	}
	m.pruneTails()
	m.seq++
	e := &entry{raw: raw, sp: sp, runtime: true, since: time.Now(), seq: m.seq}
	// The event first, as apply's: it precedes the supervisor's
	// stream.started.
	events.StreamCreated.Publish(m.env.Events, name, events.Created{Runtime: true, Template: template})
	m.start(e, !t.PublishAuth)
	next := maps.Clone(cur)
	next[name] = e
	m.streams.Store(&next)
	return nil
}

// runtimeOf counts the runtime streams of template in set.
func runtimeOf(set map[string]*entry, template string) int {
	n := 0
	for _, e := range set {
		if e.runtime && e.raw.Template == template {
			n++
		}
	}
	return n
}

// StopRuntime ends the runtime stream name for reason: it publishes
// stream.deleted{runtime, reason} before its supervisor's stream.stopped,
// leaves the set, and Env.OnRuntimeEnd is called once edit is released.
// It is false, and does nothing, for a name that is no runtime stream, and
// once the manager is closed (shutdown publishes no stream.deleted).
func (m *Manager) StopRuntime(name, reason string) bool {
	m.edit.Lock()
	cur := *m.streams.Load()
	e := cur[name]
	if m.closed || e == nil || !e.runtime {
		m.edit.Unlock()
		return false
	}
	events.StreamDeleted.Publish(m.env.Events, name, events.Deleted{Runtime: true, Reason: reason})
	e.cancel()
	next := maps.Clone(cur)
	delete(next, name)
	m.streams.Store(&next)
	m.edit.Unlock()
	m.runtimeEnded([]ended{{name: name, template: e.raw.Template, reason: reason, seq: e.seq}})
	return true
}

// Runtime returns the runtime streams, by name.
func (m *Manager) Runtime() []RuntimeInfo {
	cur := *m.streams.Load()
	var out []RuntimeInfo
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		if e := cur[name]; e.runtime {
			out = append(out, RuntimeInfo{Name: name, Template: e.raw.Template, Since: e.since, Seq: e.seq})
		}
	}
	return out
}

// IsRuntime reports whether name is a runtime stream.
func (m *Manager) IsRuntime(name string) bool {
	e := (*m.streams.Load())[name]
	return e != nil && e.runtime
}

// Resolved returns the stream name, configured or runtime, as it runs:
// resolved against its template (spec.Resolve). Its URLs are not
// redacted.
func (m *Manager) Resolved(name string) (spec.Stream, bool) {
	e := (*m.streams.Load())[name]
	if e == nil {
		return spec.Stream{}, false
	}
	return e.sp.Clone(), true
}

// Effective returns every stream, configured and runtime, resolved, by
// name. Its URLs are not redacted.
func (m *Manager) Effective() []spec.Stream {
	cur := *m.streams.Load()
	out := make([]spec.Stream, 0, len(cur))
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		out = append(out, cur[name].sp.Clone())
	}
	return out
}

// Templates returns the templates in force, by name, each a copy of its
// own. Their secrets are not redacted.
func (m *Manager) Templates() map[string]spec.Template {
	cur := *m.templates.Load()
	out := make(map[string]spec.Template, len(cur))
	for name, t := range cur {
		out[name] = cloneTemplate(t)
	}
	return out
}
