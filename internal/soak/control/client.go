package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// Client is one user of the server's API. Every write carries
// X-Requested-By and the media type of its route, and every request tries a
// 429 again, three times at most, after its Retry-After. Its errors are of
// type *APIError.
type Client struct {
	Base string // http://host:port
	User soak.User
	HTTP *http.Client

	clock   Clock // nil: RealClock
	limited atomic.Uint64
}

// Session is one session of the sessions route.
type Session struct{ ID, Stream, Output, Direction, TokenID, TokenKind string }

// APIError is a request that failed, or that the server refused. Its text
// holds fixed words and the status, never the URL or a text of the server.
// The cause that it unwraps to may quote the URL: never print it.
type APIError struct {
	Op     string // what was asked, such as "write a stream"
	Kind   string // a category of soak.Words, such as "timeout" or "http-4xx"
	Status int    // of the answer; 0 when there was none
	cause  error
}

// Error names what was asked, the category and the status.
func (e *APIError) Error() string {
	text := "control: " + e.Op + ": " + e.Kind
	if e.Status != 0 {
		text += " (status " + strconv.Itoa(e.Status) + ")"
	}
	return text
}

// Unwrap returns the cause; nil for a refusal.
func (e *APIError) Unwrap() error { return e.cause }

const (
	// clientWait bounds one request without a body. It is longer than the
	// API's own limits (WriteTimeout, and the wait for an upload's slot),
	// so a request that reaches it had no answer to come.
	clientWait = 90 * time.Second
	// clientRetries is how often a 429 is tried again.
	clientRetries = 3
	// clientMaxBody bounds an answer.
	clientMaxBody = 256 << 20
	// clientAgent is the X-Requested-By and the User-Agent of every request.
	clientAgent = "ossoak"

	mediaJSON   = "application/json"
	mediaYAML   = "application/yaml"
	mediaBinary = "application/octet-stream"
)

// NewClient returns a client that closes its connection after each request:
// an idle one is a descriptor and a goroutine of the server, which op-leak
// would count. Outside tests, nothing else makes a Client.
func NewClient(base string, u soak.User) *Client {
	return &Client{Base: base, User: u, HTTP: &http.Client{
		Transport: &http.Transport{
			DialContext:       (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			DisableKeepAlives: true,
		},
		// The API sends none, and a redirect is an answer like any other.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// RateLimited is how many 429s the client got so far. One that a retry
// overcame is in no error.
func (c *Client) RateLimited() uint64 { return c.limited.Load() }

// Warm sends one request, so that the server remembers the login before
// several come at once.
func (c *Client) Warm(ctx context.Context) error {
	_, err := c.ask(ctx, clientRequest{op: "log in", method: http.MethodGet, path: "/api/v1/me"}, nil)
	return err
}

// Get returns the status and the body of a path. A status is no error,
// whatever it is.
func (c *Client) Get(ctx context.Context, path string) (int, []byte, error) {
	a, err := c.do(ctx, clientRequest{op: "read a page", method: http.MethodGet, path: path})
	return a.status, a.body, err
}

// PutStream writes one stream, and returns what the server applied, such as
// "created", "outputs", "live" or "rebuild".
func (c *Client) PutStream(ctx context.Context, s spec.Stream) (applied string, err error) {
	return c.putJSON(ctx, "write a stream", clientStream(s.Name), s)
}

// DeleteStream deletes one stream.
func (c *Client) DeleteStream(ctx context.Context, name string) error {
	_, err := c.ask(ctx, clientRequest{op: "delete a stream", method: http.MethodDelete, path: clientStream(name)}, nil)
	return err
}

// Config returns the config's text, its secrets masked, and its ETag.
func (c *Client) Config(ctx context.Context) (body []byte, etag string, err error) {
	a, err := c.ask(ctx, clientRequest{op: "read the config", method: http.MethodGet, path: "/api/v1/config"}, nil)
	if err != nil {
		return nil, "", err
	}
	return a.body, a.header.Get("ETag"), nil
}

// PutConfig writes the whole config if it still has the ETag, and returns
// what the server applied, by stream. A mask in body stands for the secret
// that the server holds. A 412, another writer's edit, is an error like any
// other: it is not tried again.
func (c *Client) PutConfig(ctx context.Context, body []byte, etag string) (map[string]string, error) {
	r := clientRequest{
		op: "write the config", method: http.MethodPut, path: "/api/v1/config",
		media: mediaYAML, ifMatch: etag, body: bytes.NewReader(body), size: int64(len(body)),
	}
	var res struct {
		Streams []struct{ Name, Applied string }
	}
	if _, err := c.ask(ctx, r, &res); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(res.Streams))
	for _, s := range res.Streams {
		out[s.Name] = s.Applied
	}
	return out, nil
}

// Reload makes the server read its config file again.
func (c *Client) Reload(ctx context.Context) error {
	_, err := c.ask(ctx, clientRequest{op: "reload the config", method: http.MethodPost, path: "/api/v1/reload"}, nil)
	return err
}

// StreamStatus returns the status of one stream.
func (c *Client) StreamStatus(ctx context.Context, name string) (soak.StreamState, error) {
	r := clientRequest{op: "read a stream's status", method: http.MethodGet, path: clientStream(name) + "/status"}
	a, err := c.ask(ctx, r, nil)
	if err != nil {
		return soak.StreamState{}, err
	}
	st, err := clientStreamState(a.body)
	if err != nil {
		return soak.StreamState{}, r.unreadable(a.status, err)
	}
	return st, nil
}

// Mint returns a play token of a stream, with an ID of the caller's. ttl is
// rounded up to whole seconds.
func (c *Client) Mint(ctx context.Context, stream, id string, ttl time.Duration) (tok string, expiry time.Time, err error) {
	r := clientRequest{op: "mint a token", method: http.MethodPost, path: clientStream(stream) + "/token"}
	if r, err = r.withJSON(struct {
		TTLSec int64  `json:"ttl_sec"`
		ID     string `json:"id"`
		Action string `json:"action"`
	}{int64((ttl + time.Second - 1) / time.Second), id, "play"}); err != nil {
		return "", time.Time{}, err
	}
	var res struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if _, err := c.ask(ctx, r, &res); err != nil {
		return "", time.Time{}, err
	}
	return res.Token, res.ExpiresAt, nil
}

// PutVOD uploads one file of a VOD mount, from where body stands. A body
// that is no file is read into memory first, so that a 429 can be tried
// again.
func (c *Client) PutVOD(ctx context.Context, mount, path string, body io.Reader) error {
	r := clientRequest{
		op: "upload a VOD file", method: http.MethodPut, media: mediaBinary,
		path: "/api/v1/vod/" + url.PathEscape(mount) + "/files/" + (&url.URL{Path: path}).EscapedPath(),
	}
	r, err := r.withBody(body)
	if err != nil {
		return err
	}
	_, err = c.ask(ctx, r, nil)
	return err
}

// PutAsset uploads one asset.
func (c *Client) PutAsset(ctx context.Context, name string, body []byte) error {
	_, err := c.ask(ctx, clientRequest{
		op: "upload an asset", method: http.MethodPut, media: mediaBinary,
		path: "/api/v1/assets/" + url.PathEscape(name), body: bytes.NewReader(body), size: int64(len(body)),
	}, nil)
	return err
}

// Sessions returns the live sessions, publishers included.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) {
	var res struct {
		Sessions []struct {
			ID        string `json:"id"`
			Stream    string `json:"stream"`
			Output    string `json:"output"`
			Direction string `json:"direction"`
			TokenID   string `json:"token_id"`
			TokenKind string `json:"token_kind"`
		} `json:"sessions"`
	}
	// The limit is the route's largest; its default would cut a long list.
	_, err := c.ask(ctx, clientRequest{op: "read the sessions", method: http.MethodGet, path: "/api/v1/sessions?limit=10000"}, &res)
	if err != nil {
		return nil, err
	}
	out := make([]Session, len(res.Sessions))
	for i, s := range res.Sessions {
		out[i] = Session(s)
	}
	return out, nil
}

// Kick ends one session.
func (c *Client) Kick(ctx context.Context, id string) error {
	_, err := c.ask(ctx, clientRequest{op: "kick a session", method: http.MethodDelete, path: "/api/v1/sessions/" + url.PathEscape(id)}, nil)
	return err
}

// PutPolicy writes one playback policy, and returns "created", "updated" or
// "unchanged".
func (c *Client) PutPolicy(ctx context.Context, p spec.Policy) (applied string, err error) {
	return c.putJSON(ctx, "write a policy", "/api/v1/policies/"+url.PathEscape(p.Code), p)
}

// PolicyRefused returns how many plays a policy refused, by reason.
func (c *Client) PolicyRefused(ctx context.Context, code string) (map[string]uint64, error) {
	var res struct {
		Refused map[string]uint64 `json:"refused"`
	}
	_, err := c.ask(ctx, clientRequest{
		op: "read a policy's status", method: http.MethodGet, path: "/api/v1/policies/" + url.PathEscape(code) + "/status",
	}, &res)
	return res.Refused, err
}

// Activate makes an input of a stream the active one and pins it, or for
// input 0 clears the pin, and returns the HTTP status: 202, or 200 when it
// was active already. A refusal gives its status and an error.
func (c *Client) Activate(ctx context.Context, stream string, input int) (int, error) {
	a, err := c.ask(ctx, clientRequest{
		op: "switch an input", method: http.MethodPost, path: clientStream(stream) + "/inputs/" + strconv.Itoa(input) + "/activate",
	}, nil)
	return a.status, err
}

// clientStream is the path of a stream.
func clientStream(name string) string { return "/api/v1/streams/" + url.PathEscape(name) }

// clientRequest is one request to the API.
type clientRequest struct {
	op           string // of its APIError
	method, path string // path with its query
	media        string // of the body
	ifMatch      string
	body         io.ReaderAt // nil: none. Each try reads it from offset
	offset, size int64
}

// clientAnswer is the whole of an answer.
type clientAnswer struct {
	status int
	header http.Header
	body   []byte
}

// withJSON is r with v as its body.
func (r clientRequest) withJSON(v any) (clientRequest, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return r, r.failed(0, err)
	}
	r.media, r.body, r.size = mediaJSON, bytes.NewReader(b), int64(len(b))
	return r, nil
}

// withBody is r with what is left of body as its body.
func (r clientRequest) withBody(body io.Reader) (clientRequest, error) {
	if f, ok := body.(interface {
		io.ReaderAt
		io.Seeker
	}); ok {
		from, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return r, r.failed(0, err)
		}
		end, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return r, r.failed(0, err)
		}
		r.body, r.offset, r.size = f, from, max(end-from, 0)
		return r, nil
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return r, r.failed(0, err)
	}
	r.body, r.size = bytes.NewReader(b), int64(len(b))
	return r, nil
}

// failed is the error of r for a cause.
func (r clientRequest) failed(status int, cause error) error {
	return &APIError{Op: r.op, Kind: clientKind(cause), Status: status, cause: cause}
}

// unreadable is the error of r for an answer that is not the route's
// document.
func (r clientRequest) unreadable(status int, cause error) error {
	return &APIError{Op: r.op, Kind: "parse", Status: status, cause: cause}
}

// clientKind is the category of a request's failure.
func clientKind(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return "eof"
	default:
		return "other"
	}
}

// clientStatusKind is the category of a status that is no success.
func clientStatusKind(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "rate-limited"
	case status >= 400 && status <= 499:
		return "http-4xx"
	case status >= 500 && status <= 599:
		return "http-5xx"
	default:
		return "other"
	}
}

// clientLimit is how long a request with a body of n bytes may take: the
// server gives an upload 1 s per 256 KiB.
func clientLimit(n int64) time.Duration {
	const chunk = 256 << 10
	return clientWait + time.Duration((n+chunk-1)/chunk)*time.Second
}

// clientRetryAfter is the wait that a 429 asks for: whole seconds, as the
// server writes it, and 1 s for anything else.
func clientRetryAfter(text string) time.Duration {
	n, err := strconv.ParseUint(text, 10, 16)
	if err != nil {
		return time.Second
	}
	return time.Duration(n) * time.Second
}

// putJSON writes a document, and returns what the server applied.
func (c *Client) putJSON(ctx context.Context, op, path string, v any) (string, error) {
	r, err := clientRequest{op: op, method: http.MethodPut, path: path}.withJSON(v)
	if err != nil {
		return "", err
	}
	var res struct{ Applied string }
	_, err = c.ask(ctx, r, &res)
	return res.Applied, err
}

// ask is do for a request whose answer must be a 2xx, and with out also its
// JSON document. The answer is returned with the error of a refusal too.
func (c *Client) ask(ctx context.Context, r clientRequest, out any) (clientAnswer, error) {
	a, err := c.do(ctx, r)
	switch {
	case err != nil:
		return a, err
	case a.status < 200 || a.status > 299:
		return a, &APIError{Op: r.op, Kind: clientStatusKind(a.status), Status: a.status}
	case out == nil:
		return a, nil
	}
	if err := json.Unmarshal(a.body, out); err != nil {
		return a, r.unreadable(a.status, err)
	}
	return a, nil
}

// do sends r, and again after a 429, until it has another answer or the
// last try's.
func (c *Client) do(ctx context.Context, r clientRequest) (clientAnswer, error) {
	for try := 0; ; try++ {
		a, err := c.once(ctx, r)
		if err != nil || a.status != http.StatusTooManyRequests {
			return a, err
		}
		c.limited.Add(1)
		if try == clientRetries {
			return a, nil
		}
		if err := c.sleep(ctx, clientRetryAfter(a.header.Get("Retry-After"))); err != nil {
			return a, r.failed(a.status, err)
		}
	}
}

// sleep waits on the client's clock.
func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.clock == nil {
		return RealClock().Sleep(ctx, d)
	}
	return c.clock.Sleep(ctx, d)
}

// once sends r, and reads the whole answer.
func (c *Client) once(ctx context.Context, r clientRequest) (clientAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, clientLimit(r.size))
	defer cancel()
	req, err := c.request(ctx, r)
	if err != nil {
		return clientAnswer{}, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return clientAnswer{}, r.failed(0, err)
	}
	defer func() { _ = resp.Body.Close() }()
	a := clientAnswer{status: resp.StatusCode, header: resp.Header}
	if a.body, err = io.ReadAll(io.LimitReader(resp.Body, clientMaxBody)); err != nil {
		return a, r.failed(a.status, err)
	}
	return a, nil
}

// request is r as net/http sends it.
func (c *Client) request(ctx context.Context, r clientRequest) (*http.Request, error) {
	var body io.Reader
	if r.size > 0 {
		// A section of its own: the transport may read the body of a try
		// after its answer has come.
		body = io.NewSectionReader(r.body, r.offset, r.size)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, c.Base+r.path, body)
	if err != nil {
		return nil, r.failed(0, err)
	}
	req.ContentLength = r.size
	req.SetBasicAuth(c.User.Name, c.User.Password)
	req.Header.Set("User-Agent", clientAgent)
	if r.method != http.MethodGet {
		req.Header.Set("X-Requested-By", clientAgent)
	}
	if r.media != "" {
		req.Header.Set("Content-Type", r.media)
	}
	if r.ifMatch != "" {
		req.Header.Set("If-Match", r.ifMatch)
	}
	return req, nil
}

// clientStreamState reads the status document of a stream.
func clientStreamState(b []byte) (soak.StreamState, error) {
	doc := struct {
		Name       string    `json:"name"`
		State      string    `json:"state"`
		Runtime    bool      `json:"runtime"`
		Generation uint64    `json:"generation"`
		Since      time.Time `json:"since"` // null between generations
		Restarts   uint64    `json:"restarts"`
		Rebuilds   uint64    `json:"rebuilds"`
		LastError  string    `json:"last_error"`
		Switches   uint64    `json:"input_switches"`
		Active     int       `json:"active_input"`
		Pinned     int       `json:"pinned_input"`
		InputStats []struct {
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
	}{Active: -1, Pinned: -1}
	if err := json.Unmarshal(b, &doc); err != nil {
		return soak.StreamState{}, err
	}
	st := soak.StreamState{
		Name: doc.Name, State: doc.State, Runtime: doc.Runtime, Generation: doc.Generation, Since: doc.Since,
		Restarts: doc.Restarts, Rebuilds: doc.Rebuilds, Switches: doc.Switches,
		Active: doc.Active, Pinned: doc.Pinned, InputKbps: -1, LastErr: clientLastErr(doc.LastError),
	}
	for _, in := range doc.InputStats {
		if in.Index == doc.Active {
			st.InputKbps = in.BitrateKbps
		}
	}
	if doc.Transcoder != nil {
		st.Transcoder, st.TranscoderPID = true, doc.Transcoder.PID
	}
	known := func(v *float64) float64 {
		if v == nil {
			return -1
		}
		return *v
	}
	for _, r := range doc.Renditions {
		st.Rungs = append(st.Rungs, soak.Rung{Label: r.Label, FPS: known(r.FPS), Speed: known(r.Speed)})
	}
	return st, nil
}

// clientErrPrefixes are the prefixes that internal/stream gives a stream's
// last error; an input's has its number too.
var clientErrPrefixes = []string{"input", "inputs", "watermark", "transcoder", "thumbnailer", "pipeline", "dvr", "build"}

// clientLastErr is the category of a stream's last error, never its text.
func clientLastErr(text string) string {
	if text == "" {
		return ""
	}
	head, _, found := strings.Cut(text, ":")
	if word, n, ok := strings.Cut(head, " "); ok && word == "input" {
		if _, err := strconv.ParseUint(n, 10, 16); err == nil {
			head = word
		}
	}
	if found && slices.Contains(clientErrPrefixes, head) {
		return head
	}
	return "other"
}
