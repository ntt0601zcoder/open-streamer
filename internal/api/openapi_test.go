package api

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
)

type openAPIOp struct {
	Role       string                `json:"x-role"`
	TokenRole  bool                  `json:"x-token-role"`
	Security   []map[string][]string `json:"security"`
	Parameters []struct {
		Ref string `json:"$ref"`
	} `json:"parameters"`
	Responses map[string]json.RawMessage `json:"responses"`
}

type openAPISchema struct {
	Description string `json:"description"`
	Properties  map[string]struct {
		Description string `json:"description"`
	} `json:"properties"`
	Required []string `json:"required"`
}

type openAPI struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Description string `json:"description"`
	} `json:"info"`
	Security   []map[string][]string           `json:"security"`
	Paths      map[string]map[string]openAPIOp `json:"paths"`
	Components struct {
		SecuritySchemes map[string]map[string]string `json:"securitySchemes"`
		Schemas         map[string]openAPISchema     `json:"schemas"`
		Responses       map[string]json.RawMessage   `json:"responses"`
		Parameters      map[string]json.RawMessage   `json:"parameters"`
		Headers         map[string]json.RawMessage   `json:"headers"`
	} `json:"components"`
}

func parseOpenAPI(t *testing.T) openAPI {
	t.Helper()
	var doc openAPI
	require.NoError(t, json.Unmarshal(openAPIDoc, &doc))
	return doc
}

func TestOpenAPIMatchesRoutes(t *testing.T) {
	doc := parseOpenAPI(t)
	assert.True(t, strings.HasPrefix(doc.OpenAPI, "3.1."))
	assert.Equal(t, map[string]string{"type": "http", "scheme": "basic"}, doc.Components.SecuritySchemes["basicAuth"])
	// The two credentials of the API: a name and a password, or the token
	// of a sign-in. A play or a publish token is no scheme of the API.
	signInToken := doc.Components.SecuritySchemes["signInToken"]
	assert.Equal(t, "http", signInToken["type"])
	assert.Equal(t, "bearer", signInToken["scheme"])
	assert.NotEmpty(t, signInToken["description"])
	assert.Len(t, doc.Components.SecuritySchemes, 2)
	either := []map[string][]string{{"basicAuth": {}}, {"signInToken": {}}}
	assert.Equal(t, either, doc.Security, "the document's default")

	want := map[string]auth.Role{}
	wantToken := map[string]bool{}
	for _, rt := range Routes() {
		if !strings.HasPrefix(rt.Path, pathPprof) {
			// A trailing wildcard {path...} is {path} in OpenAPI.
			key := rt.Method + " " + strings.ReplaceAll(rt.Path, "...}", "}")
			want[key] = rt.Role
			wantToken[key] = rt.Token
		} else {
			assert.False(t, rt.Token, rt.Path)
		}
	}
	got := map[string]auth.Role{}
	gotToken := map[string]bool{}
	for path, ops := range doc.Paths {
		for method, op := range ops {
			key := strings.ToUpper(method) + " " + path
			got[key] = auth.Role(op.Role)
			// x-token-role absent means false (R-SE21).
			gotToken[key] = op.TokenRole
			if path == "/healthz" {
				assert.Empty(t, op.Security, "open")
				assert.Empty(t, op.Role)
				continue
			}
			// Every route takes either credential but the sign-in, which
			// takes the name and password only: a token opens no sign-in.
			signIn := key == "POST "+pathLogin
			if signIn {
				assert.Equal(t, []map[string][]string{{"basicAuth": {}}}, op.Security, key)
			} else {
				assert.Equal(t, either, op.Security, key)
			}
			for _, code := range []string{"401", "429"} {
				assert.Contains(t, op.Responses, code, key)
			}
			// An editor's route refuses a viewer. A viewer's route that
			// the token role may call too takes every role there is, so
			// no user gets a 403 from it.
			if op.Role == string(auth.Editor) {
				assert.Contains(t, op.Responses, "403", key)
			}
			if _, has := op.Responses["403"]; op.Role == string(auth.Viewer) && op.TokenRole {
				// The sign-in's 403 is no role's: it answers a sign-in
				// token in the password's place.
				assert.Equal(t, signIn, has, "%s: a 403 that no role can get, but the sign-in's", key)
			}
			// A write documents X-Requested-By.
			var params []string
			for _, p := range op.Parameters {
				params = append(params, p.Ref)
			}
			if method != "get" {
				assert.Contains(t, params, "#/components/parameters/requestedBy", key)
				assert.Contains(t, op.Responses, "400", key)
			}
		}
	}
	assert.Equal(t, want, got)
	assert.Equal(t, wantToken, gotToken, "x-token-role and Route.Token")
	for _, role := range []auth.Role{auth.Viewer, auth.Editor, auth.Token} {
		assert.Contains(t, doc.Info.Description, string(role), "the top description names the three roles")
	}
	for _, kind := range []string{"HTTP Basic", "Authorization: Bearer", "sign-in token", "play or publish token"} {
		assert.Contains(t, doc.Info.Description, kind, "the top description tells the credentials and the tokens apart")
	}
	// The 401 documents the two challenges the code sends, and no other.
	var unauth struct {
		Headers map[string]struct {
			Schema struct {
				Enum []string `json:"enum"`
			} `json:"schema"`
		} `json:"headers"`
	}
	require.NoError(t, json.Unmarshal(doc.Components.Responses["Unauthorized"], &unauth))
	assert.Equal(t, []string{realm, bearerChallenge}, unauth.Headers["WWW-Authenticate"].Schema.Enum)
	assert.Equal(t, bearerRealm, bearerChallenge)
	// The sign-in's token is the form the code makes.
	var signedIn struct {
		Properties struct {
			Token struct {
				Pattern string `json:"pattern"`
			} `json:"token"`
			IdleSec struct {
				Const int `json:"const"`
			} `json:"idle_sec"`
		} `json:"properties"`
	}
	var whole struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(openAPIDoc, &whole))
	require.NoError(t, json.Unmarshal(whole.Components.Schemas["SignedIn"], &signedIn))
	assert.Equal(t, "^"+redact.SignInPrefix+"[A-Za-z0-9_-]{43}$", signedIn.Properties.Token.Pattern)
	assert.Regexp(t, signedIn.Properties.Token.Pattern, forgedToken)
	assert.Equal(t, int(auth.SignInIdle/time.Second), signedIn.Properties.IdleSec.Const)

	// Every reference points at something.
	text := string(openAPIDoc)
	for rest := text; ; {
		i := strings.Index(rest, `"$ref": "#/components/`)
		if i < 0 {
			break
		}
		rest = rest[i+len(`"$ref": "#/components/`):]
		kind, name, _ := strings.Cut(rest[:strings.Index(rest, `"`)], "/")
		var ok bool
		switch kind {
		case "schemas":
			_, ok = doc.Components.Schemas[name]
		case "responses":
			_, ok = doc.Components.Responses[name]
		case "parameters":
			_, ok = doc.Components.Parameters[name]
		case "headers":
			_, ok = doc.Components.Headers[name]
		}
		assert.True(t, ok, "%s/%s", kind, name)
	}

	e := newEnv(t)
	rec := e.do(http.MethodGet, "/api/v1/openapi.json", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, openAPIDoc, rec.Body.Bytes(), "the same bytes")
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, "/api/v1/openapi.json").Code)
}

// TestOpenAPIDocumentIsACopy: OpenAPIDocument returns the bytes the route
// serves, and a caller that changes them changes nothing here.
func TestOpenAPIDocumentIsACopy(t *testing.T) {
	want := string(openAPIDoc)
	got := OpenAPIDocument()
	require.Equal(t, want, string(got))
	require.NotEmpty(t, got)
	for i := range got {
		got[i] = 'x'
	}
	assert.Equal(t, want, string(openAPIDoc), "the embedded document is untouched")
	assert.Equal(t, want, string(OpenAPIDocument()), "the next copy is whole")
}

// errorCodeName reports whether name is that of an error code's constant:
// code and an upper-case letter, as in codeNotFound.
func errorCodeName(name string) bool {
	rest, ok := strings.CutPrefix(name, "code")
	return ok && rest != "" && unicode.IsUpper(rune(rest[0]))
}

// TestOpenAPIErrorCodes: the enum of ErrorDetail.code is the codes the API
// answers, no more and no fewer. Those are the package's code constants:
// writeError is the one writer of the error document, and every call of it
// names its code by such a constant, so no code reaches a client without
// being in the enum.
func TestOpenAPIErrorCodes(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas struct {
				ErrorDetail struct {
					Properties struct {
						Code struct {
							Enum []string `json:"enum"`
						} `json:"code"`
					} `json:"properties"`
				} `json:"ErrorDetail"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(openAPIDoc, &doc))
	enum := doc.Components.Schemas.ErrorDetail.Properties.Code.Enum
	require.NotEmpty(t, enum)

	files, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	consts := map[string]string{} // a constant's name → its code
	used := map[string]string{}   // a constant's name → one call that names it
	calls := 0
	for _, e := range files {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, d := range f.Decls {
			gen, ok := d.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, s := range gen.Specs {
				vs := s.(*ast.ValueSpec) // a const declaration holds nothing else
				for i, id := range vs.Names {
					if !errorCodeName(id.Name) {
						continue
					}
					at := fset.Position(id.Pos()).String()
					require.Less(t, i, len(vs.Values), "%s: %s has no value of its own", at, id.Name)
					lit, ok := vs.Values[i].(*ast.BasicLit)
					require.True(t, ok && lit.Kind == token.STRING, "%s: %s is not a string literal", at, id.Name)
					code, err := strconv.Unquote(lit.Value)
					require.NoError(t, err, at)
					consts[id.Name] = code
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "writeError" {
				return true
			}
			calls++
			at := fset.Position(call.Pos()).String()
			require.Len(t, call.Args, 5, at)
			id, ok := call.Args[2].(*ast.Ident)
			if assert.True(t, ok && errorCodeName(id.Name), "%s: writeError's code is not a code constant", at) {
				used[id.Name] = at
			}
			return true
		})
	}
	require.NotZero(t, calls, "no call of writeError was found")
	for name, at := range used {
		_, ok := consts[name]
		assert.True(t, ok, "%s: %s is no constant of the package", at, name)
	}
	for name := range consts {
		_, ok := used[name]
		assert.True(t, ok, "%s is a code that nothing answers", name)
	}
	// The one error document that writeError does not write is writeJSON's
	// fallback, which holds the code of codeInternal.
	assert.Equal(t, "internal", consts["codeInternal"])

	codes := make([]string, 0, len(consts))
	for _, code := range consts {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	assert.Equal(t, slices.Compact(slices.Clone(codes)), codes, "two constants hold one code")
	got := slices.Clone(enum)
	slices.Sort(got)
	assert.Equal(t, slices.Compact(slices.Clone(got)), got, "the enum holds a code twice")
	assert.Equal(t, codes, got, "the enum of ErrorDetail.code is not the codes of the package")
}

// jsonFields returns the JSON names of a struct type's fields, embedded
// structs flattened as encoding/json does, and which of them are always
// written.
func jsonFields(t reflect.Type) (names, always []string) {
	seen := map[string]bool{}
	var walk func(t reflect.Type, depth int)
	walk = func(t reflect.Type, depth int) {
		var embedded []reflect.Type
		for i := range t.NumField() {
			f := t.Field(i)
			if f.Anonymous && f.Type.Kind() == reflect.Struct {
				embedded = append(embedded, f.Type)
				continue
			}
			tag := f.Tag.Get("json")
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" || name == "-" || seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
			if !strings.Contains(opts, "omitempty") {
				always = append(always, name)
			}
		}
		for _, e := range embedded {
			walk(e, depth+1)
		}
	}
	walk(t, 0)
	sort.Strings(names)
	sort.Strings(always)
	return names, always
}

// TestOpenAPIRendition: the limits the document gives a rendition's fields
// and the video options are the ones internal/spec checks, so that a client
// that follows the document writes what the server takes.
func TestOpenAPIRendition(t *testing.T) {
	type schema struct {
		Properties map[string]struct {
			Enum       []string `json:"enum"`
			Pattern    string   `json:"pattern"`
			Minimum    int      `json:"minimum"`
			Maximum    int      `json:"maximum"`
			MultipleOf int      `json:"multipleOf"`
		} `json:"properties"`
	}
	var doc struct {
		Components struct {
			Schemas struct {
				Rendition      schema `json:"Rendition"`
				TranscodeVideo schema `json:"TranscodeVideo"`
				Audio          schema `json:"Audio"`
				Watermark      schema `json:"Watermark"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(openAPIDoc, &doc))
	rung, video := doc.Components.Schemas.Rendition.Properties, doc.Components.Schemas.TranscodeVideo.Properties

	assert.Equal(t, []string{"", codecs.H264, codecs.H265, codecs.AV1}, rung["codec"].Enum)
	assert.Equal(t, []string{"", codecs.EncX264, codecs.EncX265, codecs.EncSVTAV1, codecs.EncNVENC}, rung["encoder"].Enum)

	// valid validates a stream with one 720p rendition, edited.
	valid := func(edit func(*spec.Rendition, *spec.VideoOptions)) error {
		r, v := spec.Rendition{Label: "a", Height: 720, BitrateKbps: 2000}, spec.VideoOptions{}
		edit(&r, &v)
		return spec.Stream{
			Name: "cam", Inputs: []spec.Input{{URL: "udp://:5000"}},
			Transcode: &spec.Transcode{Renditions: []spec.Rendition{r}, Video: &v},
		}.Validate()
	}
	require.Len(t, rung["resize_mode"].Enum, 5)
	for _, m := range rung["resize_mode"].Enum {
		assert.NoError(t, valid(func(r *spec.Rendition, _ *spec.VideoOptions) { r.Width, r.ResizeMode = 1280, m }), m)
	}
	require.Len(t, video["deinterlace"].Enum, 5)
	for _, m := range video["deinterlace"].Enum {
		assert.NoError(t, valid(func(_ *spec.Rendition, v *spec.VideoOptions) { v.Deinterlace = m }), m)
	}

	for name, set := range map[string]func(*spec.Rendition, int){
		"width":  func(r *spec.Rendition, n int) { r.Width = n },
		"height": func(r *spec.Rendition, n int) { r.Width, r.Height = 1280, n },
	} {
		p := rung[name]
		assert.Equal(t, 2, p.MultipleOf, name)
		for n, ok := range map[int]bool{p.Minimum: true, p.Minimum - 2: false, p.Maximum: true, p.Maximum + 2: false} {
			err := valid(func(r *spec.Rendition, _ *spec.VideoOptions) { set(r, n) })
			assert.Equal(t, ok, err == nil, "%s %d: %v", name, n, err)
		}
	}
	// b_frames of a codec that takes them, and the peak's least.
	bf, peak := rung["b_frames"], rung["max_bitrate_kbps"]
	for n, ok := range map[int]bool{bf.Minimum: true, bf.Minimum - 1: false, bf.Maximum: true, bf.Maximum + 1: false} {
		err := valid(func(r *spec.Rendition, _ *spec.VideoOptions) { r.BFrames = &n })
		assert.Equal(t, ok, err == nil, "b_frames %d: %v", n, err)
	}
	for n, ok := range map[int]bool{peak.Minimum: true, peak.Minimum - 1: false} {
		err := valid(func(r *spec.Rendition, _ *spec.VideoOptions) { r.MaxBitrateKbps = n })
		assert.Equal(t, ok, err == nil, "max_bitrate_kbps %d: %v", n, err)
	}
	sec := video["keyframe_interval_sec"]
	for n, ok := range map[int]bool{sec.Minimum: true, sec.Minimum - 1: false, sec.Maximum: true, sec.Maximum + 1: false} {
		err := valid(func(_ *spec.Rendition, v *spec.VideoOptions) { v.KeyframeIntervalSec = n })
		assert.Equal(t, ok, err == nil, "%d s: %v", n, err)
	}

	// The gain and the margins, which take fractions.
	fraction := func(a spec.Audio, w spec.Watermark) error {
		return spec.Stream{
			Name: "cam", Inputs: []spec.Input{{URL: "udp://:5000"}},
			Transcode: &spec.Transcode{Renditions: []spec.Rendition{{Label: "a", Height: 720, BitrateKbps: 2000}}, Audio: &a, Watermark: &w},
		}.Validate()
	}
	marks := doc.Components.Schemas.Watermark.Properties
	for name, c := range map[string]struct {
		minimum, maximum int
		set              func(float64) error
	}{
		"gain_db": {doc.Components.Schemas.Audio.Properties["gain_db"].Minimum, doc.Components.Schemas.Audio.Properties["gain_db"].Maximum, func(n float64) error {
			return fraction(spec.Audio{GainDB: n}, spec.Watermark{})
		}},
		"margin_x_pct": {marks["margin_x_pct"].Minimum, marks["margin_x_pct"].Maximum, func(n float64) error {
			return fraction(spec.Audio{}, spec.Watermark{Text: "x", MarginXPct: &n})
		}},
		"margin_y_pct": {marks["margin_y_pct"].Minimum, marks["margin_y_pct"].Maximum, func(n float64) error {
			return fraction(spec.Audio{}, spec.Watermark{Text: "x", MarginYPct: &n})
		}},
	} {
		lo, hi := float64(c.minimum), float64(c.maximum)
		for n, ok := range map[float64]bool{lo: true, lo - 0.1: false, hi: true, hi + 0.1: false, 1.5: true} {
			err := c.set(n)
			assert.Equal(t, ok, err == nil, "%s %v: %v", name, n, err)
		}
	}

	// The pattern is the shape of a rate; its range is the description's.
	rate, err := regexp.Compile(rung["framerate"].Pattern)
	require.NoError(t, err)
	for _, s := range []string{"", "1", "25", "120", "50/2", "30000/1001", "23.976", "29.97", "59.94"} {
		_, _, ok := spec.ParseFramerate(s)
		assert.True(t, ok, s)
		assert.True(t, rate.MatchString(s), s)
	}
	for _, s := range []string{"0", "025", "+25", " 25", "25.5", "1/0", "25/", "1000000/10000"} {
		_, _, ok := spec.ParseFramerate(s)
		assert.False(t, ok, s)
		assert.False(t, rate.MatchString(s), s)
	}
}

func TestOpenAPIMatchesSpec(t *testing.T) {
	doc := parseOpenAPI(t)
	types := map[string]reflect.Type{
		"Stream":              reflect.TypeFor[spec.Stream](),
		"RuntimeStream":       reflect.TypeFor[stream.RuntimeInfo](),
		"Template":            reflect.TypeFor[spec.Template](),
		"Input":               reflect.TypeFor[spec.Input](),
		"Transcode":           reflect.TypeFor[spec.Transcode](),
		"TranscodeVideo":      reflect.TypeFor[spec.VideoOptions](),
		"Rendition":           reflect.TypeFor[spec.Rendition](),
		"Audio":               reflect.TypeFor[spec.Audio](),
		"Watermark":           reflect.TypeFor[spec.Watermark](),
		"Thumbnail":           reflect.TypeFor[spec.Thumbnail](),
		"DVR":                 reflect.TypeFor[spec.DVR](),
		"Live":                reflect.TypeFor[spec.Live](),
		"Outputs":             reflect.TypeFor[spec.Outputs](),
		"Push":                reflect.TypeFor[spec.Push](),
		"Status":              reflect.TypeFor[statusDoc](), // stream.Status as the API writes it
		"StatusList":          reflect.TypeFor[statusList](),
		"Me":                  reflect.TypeFor[Me](),
		"SignedIn":            reflect.TypeFor[SignedIn](),
		"Endpoints":           reflect.TypeFor[Endpoints](),
		"StatusTrack":         reflect.TypeFor[stream.Track](),
		"StatusTranscoder":    reflect.TypeFor[stream.Transcoder](),
		"StatusPush":          reflect.TypeFor[stream.Push](),
		"StatusInput":         reflect.TypeFor[stream.InputStat](),
		"StatusInputError":    reflect.TypeFor[stream.InputError](),
		"StatusPacketLoss":    reflect.TypeFor[stream.PacketLoss](),
		"StatusRendition":     reflect.TypeFor[stream.Rendition](),
		"Outcome":             reflect.TypeFor[stream.Outcome](),
		"Activation":          reflect.TypeFor[stream.Activation](),
		"PutStreamResult":     reflect.TypeFor[putResult](),
		"ApplyResult":         reflect.TypeFor[ApplyResult](),
		"ConfigStatus":        reflect.TypeFor[ConfigStatus](),
		"CertStatus":          reflect.TypeFor[CertStatus](),
		"Asset":               reflect.TypeFor[Asset](),
		"AssetPut":            reflect.TypeFor[AssetPut](),
		"VODMount":            reflect.TypeFor[VODMount](),
		"VODEntry":            reflect.TypeFor[VODEntry](),
		"VODListing":          reflect.TypeFor[VODListing](),
		"WebhooksStatus":      reflect.TypeFor[WebhooksStatus](),
		"WebhookTargetStatus": reflect.TypeFor[webhook.Status](),
		"EventStats":          reflect.TypeFor[events.Stats](),
		"Session":             reflect.TypeFor[sessions.Record](),
		"SessionList":         reflect.TypeFor[sessionList](),
		"Token":               reflect.TypeFor[tokenResponse](),
		"DVRInfo":             reflect.TypeFor[DVRInfo](),
		"DVRRange":            reflect.TypeFor[DVRRange](),
		"DVRGap":              reflect.TypeFor[DVRGap](),
		"DVRDropped":          reflect.TypeFor[DVRDropped](),
		"Policy":              reflect.TypeFor[spec.Policy](),
		"PolicyList":          reflect.TypeFor[policyList](),
		"PutPolicyResult":     reflect.TypeFor[putPolicyResult](),
		"PolicyStatus":        reflect.TypeFor[PolicyStatus](),
		"Error":               reflect.TypeFor[errorBody](),
		"ErrorDetail":         reflect.TypeFor[errorDoc](),
	}
	for name := range doc.Components.Schemas {
		assert.Contains(t, types, name, "a schema without a Go type")
	}
	for name, typ := range types {
		sch, ok := doc.Components.Schemas[name]
		if !assert.True(t, ok, "no schema %s", name) {
			continue
		}
		assert.NotEmpty(t, sch.Description, name)
		var props []string
		for p, def := range sch.Properties {
			props = append(props, p)
			assert.NotEmpty(t, def.Description, "%s.%s has no description", name, p)
		}
		sort.Strings(props)
		fields, always := jsonFields(typ)
		assert.Equal(t, fields, props, name)
		// What the documents always hold is required, and nothing else,
		// apart from the stream document, which is also a request body: its
		// name may be left out, and outputs too.
		if !strings.HasPrefix(typ.PkgPath(), "github.com/ntt0601zcoder/open-streamer/v2/internal/spec") {
			req := append([]string(nil), sch.Required...)
			sort.Strings(req)
			assert.Equal(t, always, req, "%s: required", name)
		}
	}
	// The status document has the manager's fields, whatever the wrapper
	// does to since.
	plain, _ := jsonFields(reflect.TypeFor[stream.Status]())
	wrapped, _ := jsonFields(reflect.TypeFor[statusDoc]())
	assert.Equal(t, plain, wrapped)

	// ?secrets=1 is gone (R-T6): no operation takes it, and every
	// authenticated GET documents the 400 it is answered.
	for name, raw := range doc.Components.Parameters {
		var p struct {
			Name string `json:"name"`
		}
		require.NoError(t, json.Unmarshal(raw, &p))
		assert.NotEqual(t, "secrets", p.Name, name)
		assert.NotEqual(t, "secrets", name)
	}
	for path, ops := range doc.Paths {
		for method, op := range ops {
			for _, p := range op.Parameters {
				assert.NotContains(t, p.Ref, "secrets", "%s %s", method, path)
			}
			if method == "get" && path != "/healthz" {
				assert.Contains(t, op.Responses, "400", "%s %s", method, path)
			}
		}
	}
	var bad struct {
		Description string `json:"description"`
	}
	require.NoError(t, json.Unmarshal(doc.Components.Responses["BadRequest"], &bad))
	assert.Contains(t, bad.Description, "secrets=1")
	assert.Equal(t, 1, strings.Count(string(openAPIDoc), "secrets=1"), "only in the description of the 400")
}
