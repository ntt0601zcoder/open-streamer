package config

import (
	"errors"
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

// probeName is the name of the runtime stream a template with prefixes is
// checked by (R-TP5): any valid name serves, since a runtime stream's
// name is judged by the manager, not by config.
const probeName = "probe-x"

// templatesNode returns the value of the top-level templates key when it
// is a sequence, or nil.
func templatesNode(root *yaml.Node) *yaml.Node { return sectionNode(root, "templates") }

// templateRef is how errors name template entry i: "templates[3] (cams)",
// as entryRef names a stream entry.
func templateRef(i int, e *yaml.Node) string { return sectionRef("templates", i, e) }

// Resolved returns s as it runs under its template (spec.Resolve): the
// kept template of the name s.Template, or none when s names none or one
// that is not kept.
func (p Parsed) Resolved(s spec.Stream) spec.Stream {
	if t, ok := p.Templates[s.Template]; ok {
		return spec.Resolve(s, &t)
	}
	return spec.Resolve(s, nil)
}

// templateSet is the outcome of the templates section's checks: the
// templates kept, in the order written and by name, and the names of every
// entry, kept or not, so that a stream naming a template left out is told
// so.
type templateSet struct {
	list    []spec.Template
	byName  map[string]spec.Template
	written map[string]bool
	at      map[string]int // the kept templates' entry indexes, by name
}

// ref returns the error text a stream naming name gets, or "" when name is
// empty or a kept template.
func (ts templateSet) ref(name string) string {
	switch _, ok := ts.byName[name]; {
	case name == "" || ok:
		return ""
	case ts.written[name] && spec.ValidName(name):
		return "template: " + name + " was left out"
	case ts.written[name]:
		return "template: " + spec.Quote(name) + " was left out"
	default:
		return "template: no template named " + spec.Quote(name)
	}
}

// checkTemplates checks the template entries (at most spec.MaxTemplates;
// the caller counts the rest) of a document whose server and sessions
// sections are srv and ses and whose kept policies are ps (a template's
// playback_policy names one), in the order of R-TP5, and returns what it
// keeps and one error per failure, naming the entry ("templates[1]
// (cams): …", or "templates[1] (cams).prefixes[0]: …" for a field). An
// entry with any failure is left out. bad holds each entry's node-tree
// violations, already reported.
func checkTemplates(entries []*yaml.Node, bad [][]string, srv Server, ses Sessions, ps policySet, opt Options) (templateSet, []error) {
	ts := templateSet{byName: make(map[string]spec.Template, len(entries)), written: make(map[string]bool, len(entries))}
	var errs []error
	// The kept templates' indexes, for the overlap checks' text.
	at := make(map[string]int, len(entries))
	ts.at = at
	apps := srv.Resolved()
	for i, e := range entries {
		if name, ok := entryName(e); ok {
			ts.written[name] = true
		}
		if len(bad[i]) > 0 {
			continue
		}
		ref := templateRef(i, e)
		var t spec.Template
		if msg := decodeStrict(e, &t); msg != "" {
			errs = append(errs, fmt.Errorf("%s: %s", ref, msg))
			continue
		}
		open := len(t.Prefixes) > 0 && !t.PublishAuth
		if err := t.ValidateWith(opt.Listens); err != nil {
			// ValidateWith checks the name and then the range of
			// max_streams: an open template out of 1 to MaxStreams is
			// told the cap rule rather than the range.
			if open && spec.ValidName(t.Name) && (t.MaxStreams < 0 || t.MaxStreams > spec.MaxStreams) {
				errs = append(errs, capError(ref))
				continue
			}
			if inner := errors.Unwrap(err); inner != nil {
				err = inner
			}
			errs = append(errs, fmt.Errorf("%s.%w", ref, err))
			continue
		}
		var mine []error
		if msg := ps.ref(policyOf(t)); msg != "" {
			mine = append(mine, fmt.Errorf("%s.%s", ref, msg))
		}
		if len(t.Prefixes) == 0 {
			if t.PublishAuth {
				mine = append(mine, fmt.Errorf("%s.publish_auth: needs prefixes", ref))
			}
			if t.MaxStreams != 0 {
				mine = append(mine, fmt.Errorf("%s.max_streams: needs prefixes", ref))
			}
		}
		if open && t.MaxStreams == 0 {
			mine = append(mine, capError(ref))
		}
		if j, dup := at[t.Name]; dup {
			mine = append(mine, fmt.Errorf("%s.name: %q is repeated (templates[%d])", ref, t.Name, j))
		}
		mine = append(mine, overlaps(ref, t, ts.list, at)...)
		for j, p := range t.Prefixes {
			for _, a := range []struct{ key, v string }{
				{"server.rtmp.app", apps.RTMP.App},
				{"server.rtsp.app", apps.RTSP.App},
				{"server.srt.app", apps.SRT.App},
			} {
				if spec.PrefixesOverlap(p, a.v) {
					mine = append(mine, fmt.Errorf("%s.prefixes[%d]: overlaps %s", ref, j, a.key))
				}
			}
		}
		if len(t.Prefixes) > 0 && t.PublishAuth && ses.TokenSecret == "" {
			mine = append(mine, fmt.Errorf("%s.publish_auth: needs sessions.token_secret", ref))
		}
		// Its runtime streams' tokens need a secret to be verified, as a
		// configured stream's (R-SE3); the configured streams that inherit
		// play_auth are refused on their own.
		if len(t.Prefixes) > 0 && t.Outputs != nil && t.Outputs.PlayAuth && ses.TokenSecret == "" {
			mine = append(mine, fmt.Errorf("%s.outputs.play_auth: needs sessions.token_secret", ref))
		}
		if len(t.Prefixes) > 0 {
			// Its Validate only: a runtime stream needs the secret through
			// publish_auth and play_auth alone, checked above (R-TP7).
			probe := spec.Resolve(spec.Stream{Name: probeName, Template: t.Name}, &t)
			if err := probe.Validate(); err != nil {
				if inner := errors.Unwrap(err); inner != nil {
					err = inner
				}
				mine = append(mine, fmt.Errorf("%s: a runtime stream of it would be invalid: %w", ref, err))
			}
		}
		if len(mine) > 0 {
			errs = append(errs, mine...)
			continue
		}
		at[t.Name] = i
		ts.list = append(ts.list, t)
		ts.byName[t.Name] = t
	}
	return ts, errs
}

// policyOf is the code of t's playback_policy; "" when none.
func policyOf(t spec.Template) string {
	if t.PlaybackPolicy == nil {
		return ""
	}
	return *t.PlaybackPolicy
}

// capError is R-TP5's refusal of an open template without a cap.
func capError(ref string) error {
	return fmt.Errorf("%s.max_streams: an open template needs a cap (1 to %d)", ref, spec.MaxStreams)
}

// overlaps returns one error per prefix of t that overlaps a prefix of a
// kept template (the first it overlaps), naming both. at holds the kept
// templates' entry indexes by name. A template's own prefixes were
// compared by ValidateWith.
func overlaps(ref string, t spec.Template, kept []spec.Template, at map[string]int) []error {
	var errs []error
	for j, p := range t.Prefixes {
	find:
		for _, k := range kept {
			for l, q := range k.Prefixes {
				if spec.PrefixesOverlap(p, q) {
					errs = append(errs, fmt.Errorf("%s.prefixes[%d]: overlaps templates[%d] (%s).prefixes[%d]", ref, j, at[k.Name], k.Name, l))
					break find
				}
			}
		}
	}
	return errs
}

// listenOverlap returns the error of a resolved configured stream r with
// an RTMP listen input whose app (app: Options.ListenApp, nil knows none)
// overlaps a prefix of a kept template (spec.PrefixesOverlap), or "". The
// input's exact route wins only while its reader is registered; while it
// is not (the stream disabled, left stopped or between two builds, or its
// key rotated while the encoder still sends the old one), a publish to its
// path falls to the prefix route, and its key would be the name of a
// runtime stream, shown in logs, events, the API and metrics (R-TP19). As
// prefixes refuse the protocols' apps, the input is refused; the error
// names the input and the template, never the path.
func (ts templateSet) listenOverlap(r spec.Stream, app func(string) (string, bool)) string {
	if app == nil {
		return ""
	}
	for i, in := range r.Inputs {
		a, ok := app(in.URL)
		if !ok {
			continue
		}
		for _, t := range ts.list {
			for j, p := range t.Prefixes {
				if spec.PrefixesOverlap(p, a) {
					return fmt.Sprintf("inputs[%d].url: the listen input's app overlaps templates[%d] (%s).prefixes[%d]: publish under another app",
						i, ts.at[t.Name], t.Name, j)
				}
			}
		}
	}
	return ""
}

// publishSecret returns the error of a resolved configured stream r that
// takes a publish:// input with no token secret to verify its publishers'
// tokens (R-TP7, R-TP9), or "".
func publishSecret(r spec.Stream, ses Sessions) string {
	if ses.TokenSecret != "" {
		return ""
	}
	for i, in := range r.Inputs {
		if spec.IsPublishURL(in.URL) {
			return fmt.Sprintf("inputs[%d].url: publish:// needs sessions.token_secret", i)
		}
	}
	return ""
}

// sectionRef is how errors name entry i of the top-level list section:
// "streams[3] (cam)", the name quoted when it is not a valid name, or
// "streams[3]" when it has none.
func sectionRef(section string, i int, e *yaml.Node) string {
	ref := section + "[" + strconv.Itoa(i) + "]"
	name, ok := entryName(e)
	switch {
	case !ok:
		return ref
	case spec.ValidName(name):
		return ref + " (" + name + ")"
	default:
		if len(name) > 64 {
			name = name[:64] + "…"
		}
		return ref + " (" + strconv.Quote(name) + ")"
	}
}
