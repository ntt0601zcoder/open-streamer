package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// staleLogEvery is the shortest time between two logs of a config file that
// cannot be read for the stale check.
const staleLogEvery = 10 * time.Second

// maxReloadError is the longest last reload error kept and logged. The
// parse bounds its own errors; this bounds whatever else a reload fails
// with, such as one conflict per stream of a large file.
const maxReloadError = 16 << 10

// bounded returns s cut to maxReloadError bytes, marked when it was cut.
func bounded(s string) string {
	if len(s) <= maxReloadError {
		return s
	}
	return strings.ToValidUTF8(s[:maxReloadError], "") + "… (cut)"
}

// state is the text in force as a response shows it and its status,
// published as one immutable value. status.Stale is never set here:
// ConfigStatus asks the file.
type state struct {
	shown  *shown // the text in force and its masked form
	status api.ConfigStatus
}

// shown is one applied text and, made the first time it is asked for,
// what a response shows of it. Masking a large config takes a few hundred
// milliseconds, and most applies (one stream written) are never read back
// as text: so it is not made under s.cfg at every apply, but once per
// applied text, by the first ConfigText or PutConfig that needs it.
type shown struct {
	applied []byte // the text in force; never changed
	once    sync.Once
	masked  []byte // config.Mask(applied); nil when it could not be masked
}

// text returns the masked text, making it on the first call; nil when the
// text cannot be masked, which is logged once, scrubbed.
func (m *shown) text(log *slog.Logger) []byte {
	m.once.Do(func() {
		masked, err := config.Mask(m.applied)
		if err != nil {
			log.Error("server: config: the text cannot be shown with its secrets masked", "error", logging.Scrub(err.Error()))
			return
		}
		if m.masked = bytes.Clone(masked); m.masked == nil {
			m.masked = []byte{}
		}
	})
	return m.masked
}

// publish makes the fields cfg guards the snapshot the readers see. The
// caller holds s.cfg, or is New. The text is masked at most once per
// applied text, when it is first asked for (shown): a reload that fails,
// or an apply of the same text, keeps the snapshot's.
func (s *Server) publish() {
	st := &state{
		shown: &shown{applied: s.applied},
		status: api.ConfigStatus{
			ETag:            config.ETag(s.applied),
			LoadedAt:        s.loadedAt,
			LoadErrors:      slices.Clone(s.loadErrs),
			LastReloadAt:    s.lastReloadAt,
			LastReloadError: s.lastReloadErr,
			RestartRequired: slices.Clone(s.restart),
		},
	}
	if prev := s.state.Load(); prev != nil && bytes.Equal(prev.shown.applied, s.applied) {
		st.shown = prev.shown
	}
	s.state.Store(st)
}

// apply makes text the config in force. write says whether the text came
// over the API (and must be written) or from the file (a reload). The
// caller holds s.cfg. The webhook targets are applied live; a changed
// webhooks.file_root is restart_required (R-W9). A text that changed is
// published as config.applied, after the streams' created, updated and
// deleted events.
//
// Of the server section, the log level and the media listeners are put in
// force too, in the four steps of the package comment: a listener that
// cannot be bound refuses the text (config.Errors, naming its key) with
// nothing changed, and the streams are judged against the listeners the
// text leaves. Every other key of the section that differs from the one
// in force is restart_required.
//
// The parse is strict, so a text that still holds an entry the start
// skipped is refused with that entry's errors, whichever way it came; and
// it runs every stream's Validate, which refuses the mask wherever it is
// left: PutConfig and PutStream resolve every mask they can before this
// (R-T4), so a mask that reaches it is one they could not resolve or one
// written into the file by hand, and it is never stored.
func (s *Server) apply(ctx context.Context, text []byte, write bool) (api.ApplyResult, error) {
	p, err := config.Parse(text, s.parseOpt)
	if err != nil {
		return api.ApplyResult{}, err
	}
	// No path of the config may contain another (R-V18): the API answers
	// config.Errors 422 invalid_config, and nothing is applied.
	if errs := config.CheckPaths(p.Doc, s.path); errs != nil {
		return api.ApplyResult{}, config.Errors(errs)
	}
	// The GeoIP DB is read before anything changes, when its path, size
	// or mtime did (F): one that cannot be read refuses the whole text
	// (config.Errors, 422 invalid_config), and the DB in force stays.
	geo, err := s.geoFor(p.Doc.Sessions.GeoIPDB)
	if err != nil {
		return api.ApplyResult{}, err
	}
	// The policies of the text, compiled with that DB: the set and the DB
	// are swapped together, so no admission sees one without the other.
	set := s.compilePolicies(p.Doc.Policies, geo)
	// commit runs inside Replace, after every stream was judged and before
	// any takes its new spec. After the file is written, or with nothing
	// to write, it puts the policies and the DB in force: a stream that
	// starts serving in this edit finds its policy, and one that still
	// names a removed policy is judged by its retired rules.
	commit := func() error {
		if write && !bytes.Equal(text, s.applied) {
			if err := s.configErr(s.file.Write(text)); err != nil {
				return err // ErrStale if the file changed since the stale check
			}
		}
		s.swapPolicies(p.Doc.Policies, p.Doc.Sessions.GeoIPDB, geo, set)
		return nil
	}
	// The mounts change with the streams, in one edit (R-V16): a mount
	// that a stream with a supervisor names cannot go unless the same text
	// moves the stream off it.
	before := s.Manager().VOD()
	configured := s.Manager().List()
	// The streams and the runtime streams resolve against the templates of
	// the new text (R-TP6).
	edit := stream.Set{Streams: p.Doc.Streams, VOD: p.Mounts, Templates: p.Doc.Templates}
	// The media listeners the text asks for are bound before anything
	// changes, beside the ones in force (step 1), but for those that wait
	// for the manager's judgement (step 2).
	prev := s.live.Load().sec
	want := inForce(prev, p.Doc.Server.Resolved(), s.store != nil)
	ch, err := s.prepare(want) //nolint:contextcheck // a listener outlives the edit that binds it
	if err != nil {
		return api.ApplyResult{}, err
	}
	if ch.changed() {
		if err := s.bindListeners(ch, &edit); err != nil { //nolint:contextcheck // as prepare
			return api.ApplyResult{}, err
		}
	}
	out, err := s.Manager().ReplaceSet(ctx, edit, commit)
	if err != nil {
		ch.rollback()                 //nolint:contextcheck // as prepare: a listener started again outlives the edit
		return api.ApplyResult{}, err // nothing applied, nothing written
	}
	// The listeners are in force with the streams that were judged against
	// them (step 4); this cannot fail.
	ch.commit()
	if want.Log.Level != prev.Log.Level {
		s.setLevel(want.Log.Level)
	}
	s.warnMounts(before, p.Mounts)
	// The recordings take the resolved streams' limits at once; a
	// recording no stream names any more keeps its own (R-DV6). No I/O.
	s.configureDVR()
	// The sessions service forgets the names the text no longer has
	// (R-TP15), unless a stream of the name is in force again (a runtime
	// stream made since).
	s.forgetDeleted(configured, p.Doc.Streams)
	// A template that turned publish_auth on ends its tokenless
	// publishers (R-TP9). Only now: ReplaceSet has committed, so
	// Templates returns the new set, which autopublish.Publish's re-check
	// of a publisher that raced this apply depends on.
	s.auto.Configure(s.Manager().Templates())
	// The targets apply live, never waiting for a worker (R-W12); file
	// targets keep writing inside the started root (R-W9).
	s.hooks.Apply(webhookConfig(p.Doc.Webhooks, s.fileRoot)) //nolint:contextcheck // a worker outlives the edit that started it: it runs under its own drain context (R-W16)
	// The sessions section applies live and is never restart_required
	// (R-SE3): a new secret refuses the old tokens from the next request,
	// and the next sweep revokes the sessions of a stream with play_auth,
	// or a policy with require_token, that it no longer admits.
	s.sessions.Configure(sessionSettings(p.Doc.Sessions))
	// After a successful commit Replace never fails, so from here on the
	// bookkeeping always runs, also when ctx has ended: the client hanging
	// up changes nothing.
	if !write {
		s.file.Adopt(text)
	}
	// Only a changed users section replaces the set: an unchanged one
	// keeps its remembered logins, so an edit costs its author no PBKDF2.
	// A replaced set ends, here and now, every sign-in whose user's
	// password hash, role or streams list it changed, or whom it removed;
	// the others live on.
	if !s.users.Load().Equal(p.UserList) {
		s.users.Store(p.Users)
		s.signIns.Sync()
	}
	changed := !bytes.Equal(text, s.applied)
	s.applied, s.loadedAt = bytes.Clone(text), time.Now()
	s.skipped = false
	// The text parsed strictly, so no entry is skipped any more; what is
	// left are the streams that still cannot run, each with the reason of
	// this edit, which tried them again.
	s.loadErrs = stoppedTexts(s.Manager().Stopped())
	// What the section in force still lacks of the text's: the keys that
	// are read at the start only.
	restart := want.Diff(p.Doc.Server.Resolved())
	if restart == nil {
		restart = []string{}
	}
	if p.Doc.Webhooks.FileRoot != s.fileRoot {
		restart = append(restart, fileRootKey)
	}
	restart = append(restart, s.startedDVR.Diff(p.Doc.DVR)...)
	slices.Sort(restart)
	if len(restart) > 0 && (!write || !slices.Equal(restart, s.restart)) {
		s.log.Warn("server: config: restart required: " + strings.Join(restart, ", "))
	}
	s.restart = restart
	s.publish()
	// After Replace, so after the streams' created, updated and deleted
	// events: the text is in force when it is said.
	if changed {
		source := "file"
		if write {
			source = "api"
		}
		events.ConfigApplied.Publish(s.bus, "", events.Applied{Source: source, ETag: config.ETag(text), RestartRequired: slices.Clone(restart)})
	}
	return api.ApplyResult{Streams: out, RestartRequired: slices.Clone(restart), ETag: config.ETag(text)}, nil
}

// setLevel makes level, a server.log.level that Parse has checked, the
// level of every logger of the process, and says so at info under
// whichever of the two levels shows it.
func (s *Server) setLevel(level string) {
	lv, err := logging.ParseLevel(level)
	if err != nil {
		return
	}
	// Not "level": every line has that key already, its own level.
	const msg, attr = "server: log: the level changed", "log_level"
	if lv > s.level.Level() {
		s.log.Info(msg, attr, level)
		s.level.Set(lv)
		return
	}
	s.level.Set(lv)
	s.log.Info(msg, attr, level)
}

// bindListeners gives set the listeners the change ch leaves, for the
// manager to judge the streams against. When a unit of ch was put off
// (step 2), the manager is first asked whether it would take the set, and
// only then is a unit in the way closed and the new one started. On an
// error the change is rolled back: nothing changed, though a unit that was
// closed to make room has been started again. The caller holds s.cfg.
func (s *Server) bindListeners(ch *change, set *stream.Set) error {
	lis, err := ch.forManager()
	if err != nil {
		ch.rollback()
		return err
	}
	set.Listeners = lis
	if len(ch.deferred) == 0 {
		return nil
	}
	if err := s.Manager().Judge(*set); err != nil {
		ch.rollback()
		return err //nolint:wrapcheck // the API maps the manager's errors
	}
	if err := ch.displace(); err != nil {
		return err
	}
	// The addresses as bound, a port 0 resolved.
	if lis, err = ch.forManager(); err != nil {
		ch.rollback()
		return err
	}
	set.Listeners = lis
	return nil
}

// stale refuses a write while the file on disk is not the text in force: a
// hand edit that no reload has taken yet. The caller holds s.cfg.
func (s *Server) stale() error {
	stale, err := s.file.Stale()
	if err != nil {
		return fmt.Errorf("server: %w: %w", config.ErrStale, s.configErr(err))
	}
	if stale {
		return config.ErrStale
	}
	return nil
}

// forgetDeleted tells the sessions service to forget every stream of old
// that the streams of the new text lack and that is not in force now.
func (s *Server) forgetDeleted(old, streams []spec.Stream) {
	kept := make(map[string]struct{}, len(streams))
	for _, sp := range streams {
		kept[sp.Name] = struct{}{}
	}
	m := s.Manager()
	for _, sp := range old {
		if _, ok := kept[sp.Name]; ok {
			continue
		}
		if _, ok := m.Resolved(sp.Name); !ok {
			s.sessions.Forget(sp.Name)
		}
	}
}

// matchStream checks a per-stream If-Match: empty passes; otherwise the
// stream must exist in the config, and the value be * or its ETag. A
// runtime stream has no stored document, so only an empty If-Match passes
// for its name, as for any name the config lacks (R-TP16).
func (s *Server) matchStream(name, ifMatch string) error {
	if ifMatch == "" {
		return nil
	}
	cur, ok := s.Manager().Get(name)
	if !ok || ifMatch != "*" && ifMatch != cur.ETag() {
		return api.ErrPrecondition
	}
	return nil
}

// PutConfig makes text the config in force and the file's content. A
// mask in it stands for the stored secret and is resolved against the
// text in force (config.Unmask, R-T4); a text without masks is stored as
// the client's exact bytes. The stale check comes before If-Match: a
// client whose ETag is current still must not overwrite a hand edit.
func (s *Server) PutConfig(ctx context.Context, text []byte, ifMatch string) (api.ApplyResult, error) {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if ifMatch == "" {
		return api.ApplyResult{}, api.ErrPreconditionRequired
	}
	if err := s.stale(); err != nil {
		return api.ApplyResult{}, err
	}
	if ifMatch != config.ETag(s.applied) {
		return api.ApplyResult{}, api.ErrPrecondition
	}
	// The masked form of the text in force is the one a GET served (the
	// snapshot is published under cfg, so it is s.applied's): it is not
	// made a second time here.
	text, err := config.UnmaskWith(text, s.applied, s.state.Load().shown.text(s.log))
	if err != nil {
		return api.ApplyResult{}, err // config.Errors: one per mask it could not resolve
	}
	return s.apply(ctx, text, true)
}

// PutStream creates or replaces one stream: the entry of its name in the
// text in force, also one the start skipped. sp is the document as sent: a
// mask in it stands for the secret the stream of its name runs with, its
// template's units filled in (Manager.Resolved, a runtime stream's
// included), so a document taken from GET .../resolved can be written back
// as the stream's own (spec.Stream.Unmask, R-T4, R-TP4); everything after
// works on the unmasked document. PUT of a runtime stream's name creates
// the configured stream, which replaces it (R-TP16). A document equal to
// the raw one the stream has (spec.Stream.Same) rewrites nothing:
// the text in force is applied as it is (which still tries a stream left
// stopped again), so the file keeps its layout, blank lines included. Not
// while the text still holds entries the start skipped: one of them may
// repeat this name, and the edit removes it. stored is the document as it
// is stored afterwards.
func (s *Server) PutStream(ctx context.Context, sp spec.Stream, ifMatch string) (stream.Outcome, spec.Stream, error) {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if err := s.stale(); err != nil {
		return stream.Outcome{}, spec.Stream{}, err
	}
	if err := s.matchStream(sp.Name, ifMatch); err != nil {
		return stream.Outcome{}, spec.Stream{}, err
	}
	cur, ok := s.Manager().Get(sp.Name)
	var old *spec.Stream
	if res, rok := s.Manager().Resolved(sp.Name); rok {
		old = &res
	}
	sp, err := sp.Unmask(old)
	if err != nil {
		return stream.Outcome{}, spec.Stream{}, unmaskErrors(err)
	}
	text := s.applied
	// Same compares the raw records with every unit's presence kept, so
	// a written off value (dvr: {}) is a change (R-TP4).
	if !ok || s.skipped || !cur.Same(sp) {
		if text, err = config.SetStream(s.applied, sp); err != nil {
			return stream.Outcome{}, spec.Stream{}, err
		}
	}
	res, err := s.apply(ctx, text, true)
	if err != nil {
		return stream.Outcome{}, spec.Stream{}, err
	}
	stored, ok := s.Manager().Get(sp.Name)
	if !ok {
		stored = sp
	}
	for _, o := range res.Streams {
		if o.Name == sp.Name {
			return o, stored, nil
		}
	}
	return stream.Outcome{Name: sp.Name, Applied: "unchanged"}, stored, nil
}

// unmaskErrors turns the fields spec.Stream.Unmask or spec.Policy.Unmask
// could not resolve into config.Errors, each in the words of the
// document's Validate, which the API answers 422 invalid_config.
func unmaskErrors(err error) error {
	var refused spec.UnmaskError
	if !errors.As(err, &refused) {
		return fmt.Errorf("server: unmask: %w", err)
	}
	out := make(config.Errors, len(refused))
	for i, text := range refused {
		out[i] = errors.New("spec: validate: " + text)
	}
	return out
}

// DeleteStream removes one stream: the entries of its name in the text in
// force, also one the start skipped. A runtime stream's name is
// api.ErrRuntimeStream, whatever If-Match says: it is in no config, and
// its publisher's session is what ends it (R-TP16). Any other name the
// text does not have is config.ErrNoStream.
func (s *Server) DeleteStream(ctx context.Context, name, ifMatch string) error {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if err := s.stale(); err != nil {
		return err
	}
	if s.Manager().IsRuntime(name) {
		return api.ErrRuntimeStream
	}
	if err := s.matchStream(name, ifMatch); err != nil {
		return err
	}
	text, err := config.DeleteStream(s.applied, name)
	if err != nil {
		return err
	}
	_, err = s.apply(ctx, text, true)
	return err
}

// Reload applies the file as it is on disk; SIGHUP calls it too. On an
// error nothing changed, and the error is logged, counted, kept for
// ConfigStatus and published as config.reload_failed, as well as returned:
// a SIGHUP has no caller to tell.
//
// With server.tls it reads the certificate pair again first, before it
// takes cfg (R-S3): a new certificate never waits for an apply, and is
// taken whatever the config's reload then does. Its result is reported as
// a poll's is, and is not this function's.
func (s *Server) Reload(ctx context.Context) (api.ApplyResult, error) {
	if s.store != nil {
		s.certReload()
	}
	s.cfg.Lock()
	defer s.cfg.Unlock()
	text, err := s.file.Read()
	err = s.configErr(err)
	var res api.ApplyResult
	if err == nil {
		res, err = s.apply(ctx, text, false)
	}
	now := time.Now()
	s.lastReloadAt = &now
	if err != nil {
		// The log, the status and the event name the config file by its
		// role, never its path.
		s.lastReloadErr = bounded(logging.Scrub(s.hideConfigPath(err.Error())))
		s.reloadsFailed.Add(1)
		s.log.Error("server: config: reload failed", "error", s.lastReloadErr)
		events.ConfigReloadFailed.Publish(s.bus, "", events.Failure{Error: events.ErrorText(s.lastReloadErr)})
		s.publish()
		return api.ApplyResult{}, err
	}
	s.lastReloadErr = ""
	s.reloadsOK.Add(1)
	s.log.Info("server: config: reloaded", "streams", len(res.Streams))
	s.publish()
	return res, nil
}

// ConfigText returns the text in force as a response shows it, masked by
// config.Mask, and the ETag of the text itself (R-T12). The text is nil
// when it could not be masked. It never waits for an apply; the first
// call for an applied text masks it, and the calls beside it wait for
// that.
func (s *Server) ConfigText() ([]byte, string) {
	st := s.state.Load()
	return bytes.Clone(st.shown.text(s.log)), st.status.ETag
}

// ConfigStatus returns the status of the config in force, with Stale asked
// of the file now: a hand edit is not something the server sees happen, and
// the certificate asked of its store now: a poll changes it outside cfg. It
// never waits for an apply. A file that cannot be read is stale.
func (s *Server) ConfigStatus() api.ConfigStatus {
	status := s.state.Load().status
	status.LoadErrors = slices.Clone(status.LoadErrors)
	status.RestartRequired = slices.Clone(status.RestartRequired)
	stale, err := s.file.Stale()
	status.Stale = stale
	if s.store != nil {
		// The API writes nil names as [].
		c := s.store.Info()
		// The files are named by their keys, never their paths.
		status.Certificate = &api.CertStatus{NotAfter: c.NotAfter, Names: c.DNSNames, LoadedAt: c.LoadedAt, LastError: s.hideTLSPaths(c.LastError)}
	}
	if err != nil {
		now := time.Now().UnixNano()
		if last := s.staleLogged.Load(); (last == 0 || now-last >= int64(staleLogEvery)) && s.staleLogged.CompareAndSwap(last, now) {
			s.log.Error("server: config: the file cannot be read", "error", s.configErr(err).Error())
		}
	}
	return status
}

// Get returns the spec of a stream, as it was given.
func (s *Server) Get(name string) (spec.Stream, bool) { return s.Manager().Get(name) }

// List returns every stream's spec, sorted by name.
func (s *Server) List() []spec.Stream { return s.Manager().List() }

// Resolved returns the document a configured or a runtime stream runs, its
// template's units filled in (R-TP4); its secrets are not redacted here.
func (s *Server) Resolved(name string) (spec.Stream, bool) { return s.Manager().Resolved(name) }

// Runtime returns the runtime streams, by name (R-TP16).
func (s *Server) Runtime() []stream.RuntimeInfo { return s.Manager().Runtime() }

// MayMintName reports whether a token of action may be minted for the
// stream name (R-TP16); the caller has checked the user's role and
// allowlist. A play token: the config has the name, a runtime stream has
// it, or a prefix route of any template can make it. A publish token: a
// configured stream that reads publish:// (it always takes a token, on its
// app route and on its template's prefix route), or a name a prefix route
// of a publish_auth template can make (R-TP9). Any other name, valid or
// not, is false.
func (s *Server) MayMintName(action token.Action, name string) bool {
	if !spec.ValidName(name) {
		return false
	}
	m := s.Manager()
	tmpls := m.Templates()
	switch action {
	case token.Play:
		if _, ok := m.Get(name); ok || m.IsRuntime(name) {
			return true
		}
		return prefixRouted(tmpls, name, false)
	case token.Publish:
		if _, ok := m.Get(name); ok {
			sp, rok := m.Resolved(name)
			return rok && sp.Publishes()
		}
		return prefixRouted(tmpls, name, true)
	}
	return false
}

// prefixRouted reports whether a prefix route of one of tmpls makes the
// stream name (<joined prefix>-<segment>, R-TP8): with auth, only the
// routes of a template with publish_auth.
func prefixRouted(tmpls map[string]spec.Template, name string, auth bool) bool {
	for _, t := range tmpls {
		if !t.AcceptsPublish() || auth && !t.PublishAuth {
			continue
		}
		for _, p := range t.Prefixes {
			if seg, ok := strings.CutPrefix(name, spec.JoinName(p, "")); ok && seg != "" {
				return true
			}
		}
	}
	return false
}

// Status returns the state of a stream, with its live play sessions by
// output (R-SE14): each output that is on, zero included, and {} while it
// is stopped.
func (s *Server) Status(name string) (stream.Status, bool) {
	st, ok := s.Manager().Status(name)
	if !ok {
		return st, false
	}
	st.Sessions = s.statusSessions(st)
	return st, true
}

// Shot returns the latest thumbnail of a stream and when it arrived.
func (s *Server) Shot(name string) (picture.Shot, time.Time, bool) { return s.Manager().Shot(name) }
