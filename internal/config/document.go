package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// Version is the only config version this build reads, and MaxBytes the
// largest config text.
const (
	Version  = 1
	MaxBytes = 4 << 20
)

// The bounds of what a parse reports, so that neither its work nor its
// error text (which is logged, kept as the last reload error and sent to
// the client) grows with a hostile document.
const (
	// MaxErrors is how many errors Parse and ParseLenient report, each
	// list followed by one "and N more" when there were more.
	MaxErrors = 100
	// maxEntryErrors is how many reasons one stream entry's error joins.
	maxEntryErrors = 10
	// maxMessage is the longest message taken from the YAML library.
	maxMessage = 300
)

// Document is the whole config file. VOD is the vod section's mounts, in
// the order written; Webhooks and Sessions are their sections as written,
// their defaults not filled in (Webhooks.Resolved, Sessions.Resolved); DVR
// is the dvr section, the zero DVR (DVR off) without one. Policies,
// Templates and Streams are the entries kept, as written: a stream is not
// resolved against its template here (Parsed.Resolved does it).
type Document struct {
	Version   int             `yaml:"version"`
	Server    Server          `yaml:"server"`
	Users     []User          `yaml:"users"`
	Sessions  Sessions        `yaml:"sessions,omitempty"`
	VOD       []vod.Mount     `yaml:"vod,omitempty"`
	Webhooks  Webhooks        `yaml:"webhooks,omitempty"`
	DVR       DVR             `yaml:"dvr,omitempty"`
	Policies  []spec.Policy   `yaml:"policies,omitempty"`
	Templates []spec.Template `yaml:"templates,omitempty"`
	Streams   []spec.Stream   `yaml:"streams"`
}

// User is one entry of the users section.
type User struct {
	Name     string `yaml:"name"`
	Role     string `yaml:"role"`     // "viewer", "editor" or "token"
	Password string `yaml:"password"` // a hash made by openstreamer hash-password; write-only
	// Streams, optional, are the only streams the user may mint a token for
	// (R-SE21); absent or null (`streams:` with no value), every stream; an
	// empty list is refused. A document without it is written
	// without it, as before.
	Streams []string `yaml:"streams,omitempty"`
}

// Options tune Parse. RequiredIterations, tests only, is the iteration
// count every user's hash must have; 0 means auth.Iterations (600000).
// cmd/openstreamer never sets it. Listens reports whether an input URL
// listens (ingest.Listens), for the rule that a template with prefixes
// holds no listen input (R-TP5); nil knows none. ListenApp returns the app
// of an RTMP listen input, its publish path without the stream key
// (ingest.ListenApp), for the rule that such an input's app overlaps no
// template prefix; nil knows none.
type Options struct {
	RequiredIterations int
	Listens            func(url string) bool
	ListenApp          func(url string) (app string, ok bool)
}

// Parsed is a parsed document. UserList holds the parsed users, for
// auth.Users.Equal; Mounts holds Doc.VOD checked, and is the zero Mounts
// without a vod section. Templates holds Doc.Templates by name, and
// Policies Doc.Policies by code.
type Parsed struct {
	Doc       Document
	Users     *auth.Users
	UserList  []auth.User
	Mounts    vod.Mounts
	Templates map[string]spec.Template
	Policies  map[string]spec.Policy
}

// SyntaxError is a text that is not one YAML document of the expected
// shape. Its Error hides the values the YAML library quotes between
// backquotes ("cannot unmarshal !!str `hunter2` into int"), since one may
// be a secret typed on the wrong line: in each error entry, everything
// from the first backquote to the last, newlines included, reads `…`. It
// has no Unwrap, so the library's own message cannot be reached and
// printed by accident.
type SyntaxError struct{ Err error }

func (e *SyntaxError) Error() string {
	var te *yaml.TypeError
	if errors.As(e.Err, &te) {
		return "config: yaml: unmarshal errors: " + strings.Join(capped(cutEach(te.Errors), MaxErrors), "; ")
	}
	return "config: " + public(e.Err.Error())
}

// capped returns the first limit of msgs, followed by "and N more" when
// there are more.
func capped(msgs []string, limit int) []string {
	if len(msgs) <= limit {
		return msgs
	}
	return append(slices.Clone(msgs[:limit]), fmt.Sprintf("and %d more", len(msgs)-limit))
}

// cappedErrors is capped for errors, with limit MaxErrors.
func cappedErrors(errs []error) []error {
	if len(errs) <= MaxErrors {
		return errs
	}
	return append(slices.Clone(errs[:MaxErrors]), fmt.Errorf("and %d more", len(errs)-MaxErrors))
}

// fieldRE finds the key the YAML library names in an unknown-key message.
var fieldRE = regexp.MustCompile(`field (.*) not found in type `)

// public makes a message of the YAML library fit for a client: the values
// it quotes are hidden (cutValue), an unknown key is cut to 64 bytes, the
// names of this package's private types are replaced, the whole is cut to
// maxMessage bytes, and a password hash in it is hidden: "password:" with
// no blank after it, in a flow mapping, makes the hash a part of the key.
func public(msg string) string {
	msg = cutValue(msg)
	msg = fieldRE.ReplaceAllStringFunc(msg, func(m string) string {
		key := fieldRE.FindStringSubmatch(m)[1]
		if len(key) <= 64 {
			return m
		}
		return "field " + strings.ToValidUTF8(key[:64], "") + "… not found in type "
	})
	msg = strings.ReplaceAll(msg, "in type config.rawDocument", "at the top level of the config")
	msg = strings.ReplaceAll(msg, "into config.rawDocument", "into the config document")
	if len(msg) > maxMessage {
		msg = strings.ToValidUTF8(msg[:maxMessage], "") + "…"
	}
	return redact.Hashes(msg)
}

// Errors is every validation error of a document.
type Errors []error

func (e Errors) Error() string {
	s := make([]string, len(e))
	for i, err := range e {
		s[i] = err.Error()
	}
	return strings.Join(s, "; ")
}

// The node-tree rules.
const (
	msgAnchor  = "anchors, aliases and merge keys are not supported"
	msgNumber  = "write the number as a plain decimal integer, or quote it if it is text"
	msgDecimal = "write the number as a plain decimal, such as 2 or 2.5"
	msgBinary  = "!!binary is not supported"
)

// decimalRE is the only form a number may take in the config, but for the
// values of fractionKeys.
var decimalRE = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// fractionRE is the form of a number of fractionKeys: JSON's, whose
// exponent the library writes for a number under 0.0001.
var fractionRE = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?(e[-+]?[0-9]+)?$`)

// fractionKeys are the keys that take a fraction, each the only one of its
// name in the config.
var fractionKeys = []string{"gain_db", "margin_x_pct", "margin_y_pct"}

// userNameRE is auth's user name rule, checked here so each bad name is
// reported at its own place; auth.NewUsers checks it again.
var userNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// lineRE finds the line numbers in the YAML library's messages.
var lineRE = regexp.MustCompile(`line ([0-9]+)`)

// rawDocument is Document with each policy, template and stream entry
// left as a node, so that the top level decodes strictly and each entry
// can be decoded, and skipped, on its own.
type rawDocument struct {
	Version   int         `yaml:"version"`
	Server    Server      `yaml:"server"`
	Users     []User      `yaml:"users"`
	Sessions  Sessions    `yaml:"sessions"`
	VOD       []vod.Mount `yaml:"vod"`
	Webhooks  Webhooks    `yaml:"webhooks"`
	DVR       DVR         `yaml:"dvr"`
	Policies  []yaml.Node `yaml:"policies"`
	Templates []yaml.Node `yaml:"templates"`
	Streams   []yaml.Node `yaml:"streams"`
}

// Parse is strict (R-D4): one document, known keys only, at most MaxBytes;
// then every check, collecting every error. It returns *SyntaxError or
// Errors.
func Parse(text []byte, opt Options) (Parsed, error) {
	p, skipped, err := parse(text, opt)
	var all Errors
	if err != nil {
		var es Errors
		if !errors.As(err, &es) {
			return Parsed{}, err
		}
		all = append(all, es...)
	}
	all = append(all, skipped...)
	if len(all) > 0 {
		return Parsed{}, Errors(cappedErrors(all))
	}
	return p, nil
}

// ParseLenient is Parse for the start: a stream entry that does not
// decode, fails Validate, breaks a node-tree rule or repeats a name is left
// out of Doc.Streams and reported in skipped ("streams[3] (cam): …"); so
// is a template entry that fails a check of its own ("templates[1] (cams):
// …"), and with it every stream that names it ("streams[3] (cam): line 9:
// template: cams was left out"); and so is a policy entry that fails a
// check of its own ("policies[0] (geo): …"), past the first
// spec.MaxPolicies included, and with it every template and stream that
// names it ("… playback_policy: geo was left out"). Every other error is
// err, as from Parse, and then nothing else is returned.
func ParseLenient(text []byte, opt Options) (p Parsed, skipped []error, err error) {
	p, skipped, err = parse(text, opt)
	if err != nil {
		var es Errors
		if errors.As(err, &es) {
			err = Errors(cappedErrors(es))
		}
		return Parsed{}, nil, err
	}
	return p, cappedErrors(skipped), nil
}

// parse does the work of Parse and ParseLenient. err is a *SyntaxError or
// the Errors outside policies, templates and streams; skipped are the
// policy, template and stream entries' errors, in that order. When err is
// not nil, p is empty.
//
// The policies are checked first (checkPolicies), then the templates
// (checkTemplates, which checks each one's playback_policy); then each
// stream: its raw shape, the template it names, the policy it names
// itself (one it inherits was checked on its template), Validate of it
// resolved against that template, play_auth and publish:// against the
// token secret, also resolved, and its name once.
func parse(text []byte, opt Options) (p Parsed, skipped []error, err error) {
	if len(text) > MaxBytes {
		return Parsed{}, nil, &SyntaxError{Err: fmt.Errorf("the text is larger than %d bytes", MaxBytes)}
	}
	root, err := decodeNode(text)
	if err != nil {
		return Parsed{}, nil, &SyntaxError{Err: err}
	}
	seq, tseq, pseq := streamsNode(root), templatesNode(root), policiesNode(root)
	top := walk(root, true, seq, tseq, pseq)
	// The entries past the limits are counted, which fails the parse (for
	// policies, the entry error of the first of them), and not looked at.
	pentries, _ := limited(pseq, spec.MaxPolicies)
	tentries, ttotal := limited(tseq, spec.MaxTemplates)
	entries, total := limited(seq, spec.MaxStreams)
	pbad, pskipped := entryViolations(pentries, policyRef)
	tbad, tskipped := entryViolations(tentries, templateRef)
	bad, sskipped := entryViolations(entries, entryRef)
	skipped = slices.Concat(pskipped, tskipped, sskipped)
	if len(top) > 0 {
		errs := make(Errors, len(top))
		for i, v := range top {
			errs[i] = errors.New(v.String())
		}
		return Parsed{}, skipped, errs
	}

	var raw rawDocument
	dec := yaml.NewDecoder(bytes.NewReader(text))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		return Parsed{}, nil, &SyntaxError{Err: err}
	}

	var errs Errors
	if raw.Version != Version {
		errs = append(errs, fmt.Errorf("version: %d, want %d", raw.Version, Version))
	}
	errs = append(errs, raw.Server.check()...)
	errs = append(errs, raw.Webhooks.check()...)
	errs = append(errs, raw.Sessions.check()...)
	errs = append(errs, raw.DVR.check()...)
	list, users, uerrs := checkUsers(raw.Users, opt)
	errs = append(errs, uerrs...)
	mounts, verrs := checkVOD(raw.VOD)
	errs = append(errs, verrs...)
	if ttotal > spec.MaxTemplates {
		errs = append(errs, fmt.Errorf("templates: %d templates, want at most %d", ttotal, spec.MaxTemplates))
	}
	if total > spec.MaxStreams {
		errs = append(errs, fmt.Errorf("streams: %d streams, want at most %d", total, spec.MaxStreams))
	}

	ps, perrs := checkPolicies(pseq, pentries, pbad, raw.Sessions)
	// After the policies' node-tree errors, before the templates'.
	skipped = slices.Insert(skipped, len(pskipped), perrs...)
	ts, terrs := checkTemplates(tentries, tbad, raw.Server, raw.Sessions, ps, opt)
	// After the templates' node-tree errors, before the streams'.
	skipped = slices.Insert(skipped, len(pskipped)+len(perrs)+len(tskipped), terrs...)

	streams := make([]spec.Stream, 0, len(entries))
	first := make(map[string]int, len(entries))
	for i, e := range entries {
		if len(bad[i]) > 0 {
			continue
		}
		ref := entryRef(i, e)
		s, msg := decodeEntry(e)
		if msg != "" {
			skipped = append(skipped, fmt.Errorf("%s: %s", ref, msg))
			continue
		}
		if msg := ts.ref(s.Template); msg != "" {
			skipped = append(skipped, fmt.Errorf("%s: line %d: %s", ref, e.Line, msg))
			continue
		}
		if msg := ps.ref(s.Policy()); msg != "" {
			skipped = append(skipped, fmt.Errorf("%s: line %d: %s", ref, e.Line, msg))
			continue
		}
		r := Parsed{Templates: ts.byName}.Resolved(s)
		if err := r.Validate(); err != nil {
			if inner := errors.Unwrap(err); inner != nil {
				err = inner
			}
			skipped = append(skipped, fmt.Errorf("%s: line %d: %w", ref, e.Line, err))
			continue
		}
		// A protected stream cannot be served without a secret to verify
		// its tokens (R-SE3), nor a publish:// input take a publisher
		// (R-TP7): the entry fails as one that fails Validate.
		if r.Out().PlayAuth && raw.Sessions.TokenSecret == "" {
			skipped = append(skipped, fmt.Errorf("%s: line %d: outputs.play_auth: needs sessions.token_secret", ref, e.Line))
			continue
		}
		if msg := publishSecret(r, raw.Sessions); msg != "" {
			skipped = append(skipped, fmt.Errorf("%s: line %d: %s", ref, e.Line, msg))
			continue
		}
		if msg := ts.listenOverlap(r, opt.ListenApp); msg != "" {
			skipped = append(skipped, fmt.Errorf("%s: line %d: %s", ref, e.Line, msg))
			continue
		}
		if j, dup := first[s.Name]; dup {
			skipped = append(skipped, fmt.Errorf("%s: line %d: name: %q is repeated (streams[%d])", ref, e.Line, s.Name, j))
			continue
		}
		first[s.Name] = i
		streams = append(streams, s)
	}
	if len(errs) > 0 {
		return Parsed{}, skipped, errs
	}
	return Parsed{
		Doc: Document{
			Version: raw.Version, Server: raw.Server, Users: raw.Users, Sessions: raw.Sessions,
			VOD: raw.VOD, Webhooks: raw.Webhooks, DVR: raw.DVR, Policies: ps.list, Templates: ts.list, Streams: streams,
		},
		Users:     users,
		UserList:  list,
		Mounts:    mounts,
		Templates: ts.byName,
		Policies:  ps.byCode,
	}, skipped, nil
}

// decodeNode decodes the one document of text into a node tree.
func decodeNode(text []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(text))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("no document")
		}
		return nil, err
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("more than one document")
	}
	return &root, nil
}

// topMapping returns the document's top-level mapping, or nil.
func topMapping(root *yaml.Node) *yaml.Node {
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	return root.Content[0]
}

// streamsNode returns the value of the top-level streams key when it is a
// sequence, or nil.
func streamsNode(root *yaml.Node) *yaml.Node { return sectionNode(root, "streams") }

// sectionNode returns the value of the top-level key when it is a
// sequence, or nil.
func sectionNode(root *yaml.Node, key string) *yaml.Node {
	m := topMapping(root)
	if m == nil {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k, v := m.Content[i], m.Content[i+1]; k.Kind == yaml.ScalarNode && k.Value == key && v.Kind == yaml.SequenceNode {
			return v
		}
	}
	return nil
}

// limited returns the first limit entries of the sequence seq (nil for
// none) and how many it has.
func limited(seq *yaml.Node, limit int) ([]*yaml.Node, int) {
	if seq == nil {
		return nil, 0
	}
	if len(seq.Content) > limit {
		return seq.Content[:limit], len(seq.Content)
	}
	return seq.Content, len(seq.Content)
}

// entryViolations returns each entry's node-tree violations, and one error
// per entry that has any, named by ref.
func entryViolations(entries []*yaml.Node, ref func(int, *yaml.Node) string) (bad [][]string, errs []error) {
	bad = make([][]string, len(entries))
	for i, e := range entries {
		for _, v := range walk(e, true) {
			bad[i] = append(bad[i], v.String())
		}
		if len(bad[i]) > 0 {
			errs = append(errs, fmt.Errorf("%s: %s", ref(i, e), strings.Join(capped(bad[i], maxEntryErrors), "; ")))
		}
	}
	return bad, errs
}

// violation is one break of a node-tree rule.
type violation struct {
	line int
	msg  string
}

func (v violation) String() string { return fmt.Sprintf("line %d: %s", v.line, v.msg) }

// walk returns the node-tree violations under n, in document order, one
// per line and rule. The children of each skip are not visited (a skip
// itself is; a nil one is none). numbers adds the plain-decimal rule (a
// fraction passes as the value of one of fractionKeys) and the refusal of
// !!binary to the anchor rule.
func walk(n *yaml.Node, numbers bool, skip ...*yaml.Node) []violation {
	var out []violation
	seen := map[violation]bool{}
	add := func(line int, msg string) {
		v := violation{line, msg}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	// key is the mapping key n is the value of, "" for any other node.
	var visit func(n *yaml.Node, key string)
	visit = func(n *yaml.Node, key string) {
		if n.Anchor != "" || n.Kind == yaml.AliasNode {
			add(n.Line, msgAnchor)
		}
		if numbers && n.ShortTag() == binaryTag {
			add(n.Line, msgBinary)
		}
		switch n.Kind {
		case yaml.AliasNode:
			return // its target is checked where it is written
		case yaml.ScalarNode:
			re, msg := decimalRE, msgNumber
			if slices.Contains(fractionKeys, key) {
				re, msg = fractionRE, msgDecimal
			}
			if t := n.ShortTag(); numbers && (t == "!!int" || t == "!!float") && !re.MatchString(n.Value) {
				add(n.Line, msg)
			}
		case yaml.MappingNode:
			for i := 0; i < len(n.Content); i += 2 {
				if n.Content[i].ShortTag() == "!!merge" {
					add(n.Content[i].Line, msgAnchor)
				}
			}
		case yaml.DocumentNode, yaml.SequenceNode:
		}
		if slices.Contains(skip, n) {
			return
		}
		for i, c := range n.Content {
			key := ""
			if n.Kind == yaml.MappingNode && i%2 == 1 && n.Content[i-1].Kind == yaml.ScalarNode {
				key = n.Content[i-1].Value
			}
			visit(c, key)
		}
	}
	visit(n, "")
	return out
}

// entryName returns the value of a stream entry's name key, when the entry
// is a mapping with a scalar name (entryKey).
func entryName(e *yaml.Node) (string, bool) { return entryKey(e, "name") }

// entryKey returns the value of an entry's key (a stream's or a
// template's name, a policy's code), when the entry is a mapping with a
// scalar under it. A value or a key tagged !!binary is none: its text is
// base64 of what the decoder reads, and a mask must not be resolved
// against another entry by it.
func entryKey(e *yaml.Node, key string) (string, bool) {
	if e.Kind != yaml.MappingNode {
		return "", false
	}
	for i := 0; i+1 < len(e.Content); i += 2 {
		k, v := e.Content[i], e.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Value == key && v.Kind == yaml.ScalarNode && k.ShortTag() != binaryTag && v.ShortTag() != binaryTag {
			return v.Value, true
		}
	}
	return "", false
}

// entryRef is how errors name stream entry i: "streams[3] (cam)", the name
// quoted when it is not a valid name, or "streams[3]" when it has none.
func entryRef(i int, e *yaml.Node) string { return sectionRef("streams", i, e) }

// decodeEntry decodes one stream entry strictly: a node cannot be decoded
// strictly by itself, so it is encoded back to text first. On failure it
// returns the message, values hidden, with the snippet's line numbers moved
// to the file's: exact for the entry's first line and for entries in the
// library's own formatting, which the re-encoding keeps line for line.
func decodeEntry(e *yaml.Node) (spec.Stream, string) {
	var s spec.Stream
	if msg := decodeStrict(e, &s); msg != "" {
		return spec.Stream{}, msg
	}
	return s, ""
}

// decodeStrict is decodeEntry for any entry: it decodes e into out, a
// pointer, and returns "" or the message.
func decodeStrict(e *yaml.Node, out any) string {
	c := *e
	c.HeadComment, c.FootComment = "", ""
	b, err := yaml.Marshal(&c)
	if err != nil {
		return "the entry cannot be encoded"
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		var msgs []string
		var te *yaml.TypeError
		if errors.As(err, &te) {
			msgs = capped(cutEach(te.Errors), maxEntryErrors)
		} else {
			msgs = []string{public(strings.TrimPrefix(err.Error(), "yaml: "))}
		}
		off := e.Line - 1
		for i, m := range msgs {
			msgs[i] = lineRE.ReplaceAllStringFunc(m, func(s string) string {
				n, _ := strconv.Atoi(s[len("line "):])
				return "line " + strconv.Itoa(n+off)
			})
		}
		return strings.Join(msgs, "; ")
	}
	return ""
}

// cutValue replaces everything from the first backquote of s to its last
// by `…`, or from a lone backquote to the end.
func cutValue(s string) string {
	i := strings.IndexByte(s, '`')
	if i < 0 {
		return s
	}
	j := strings.LastIndexByte(s, '`')
	if j == i {
		return s[:i] + "`…`"
	}
	return s[:i] + "`…`" + s[j+1:]
}

// cutEach is public for each of at most MaxErrors+1 entries; the rest are
// kept as they are, for capped to count.
func cutEach(entries []string) []string {
	out := slices.Clone(entries)
	for i := range min(len(out), MaxErrors+1) {
		out[i] = public(out[i])
	}
	return out
}

// checkUsers checks the users section and builds the user set. Its errors
// never contain a password field.
func checkUsers(list []User, opt Options) ([]auth.User, *auth.Users, []error) {
	required := opt.RequiredIterations
	if required == 0 {
		required = auth.Iterations
	}
	var errs []error
	if len(list) > auth.MaxUsers {
		// Not looked at one by one: each would cost a hash parse and an
		// error.
		return nil, nil, []error{fmt.Errorf("users: %d users, want at most %d", len(list), auth.MaxUsers)}
	}
	out := make([]auth.User, 0, len(list))
	seen := make(map[string]bool, len(list))
	editor := false
	for i, u := range list {
		who := userRef(u.Name)
		if who != "" {
			if seen[u.Name] {
				errs = append(errs, fmt.Errorf("users[%d].name: user %q appears twice", i, u.Name))
			}
			seen[u.Name] = true
		} else {
			errs = append(errs, fmt.Errorf("users[%d].name: must match %s", i, userNameRE))
		}
		role := auth.Role(u.Role)
		switch role {
		case auth.Editor:
			editor = true
		case auth.Viewer, auth.Token:
		default:
			errs = append(errs, fmt.Errorf("users[%d].role: %swant viewer, editor or token", i, who))
		}
		errs = append(errs, checkUserStreams(i, who, u.Streams)...)
		h, err := auth.ParseHash(u.Password, 1)
		switch {
		case u.Password == redact.Mask:
			// PutConfig resolved every mask it could (resolveUsers): this
			// one was written into the file by hand.
			errs = append(errs, fmt.Errorf("users[%d].password: %s%s", i, who, msgMask))
		case err != nil:
			errs = append(errs, fmt.Errorf("users[%d].password: %s%w", i, who, err))
		case h.Iterations != required:
			errs = append(errs, fmt.Errorf("users[%d].password: %sthe hash has %d iterations, want %d", i, who, h.Iterations, required))
		}
		out = append(out, auth.User{Name: u.Name, Role: role, Hash: h, Streams: u.Streams})
	}
	if !editor {
		errs = append(errs, errors.New("users: no editor"))
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}
	users, err := auth.NewUsers(out)
	if err != nil {
		return nil, nil, []error{fmt.Errorf("users: %w", err)}
	}
	return out, users, nil
}

// userRef is how an error names a user after its key: `user "ops": `, or
// "" when name is no valid user name, which is then not quoted.
func userRef(name string) string {
	if !userNameRE.MatchString(name) {
		return ""
	}
	return fmt.Sprintf("user %q: ", name)
}

// checkUserStreams checks users[i].streams: absent, or 1 to spec.MaxStreams
// stream names (spec.ValidName), each once. A name need not be a stream of
// the config. who is userRef of its name.
func checkUserStreams(i int, who string, list []string) []error {
	switch {
	case list == nil:
		return nil
	case len(list) == 0:
		return []error{fmt.Errorf("users[%d].streams: lists no stream; omit it for every stream", i)}
	case len(list) > spec.MaxStreams:
		// Not looked at one by one, as the users themselves.
		return []error{fmt.Errorf("users[%d].streams: %s%d streams, want at most %d", i, who, len(list), spec.MaxStreams)}
	}
	var errs []error
	seen := make(map[string]bool, len(list))
	for j, s := range list {
		switch {
		case !spec.ValidName(s):
			errs = append(errs, fmt.Errorf("users[%d].streams[%d]: %sno stream name", i, j, who))
		case seen[s]:
			errs = append(errs, fmt.Errorf("users[%d].streams[%d]: %sstream %q appears twice", i, j, who, s))
		}
		seen[s] = true
	}
	return errs
}
