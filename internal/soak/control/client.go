package control

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
)

// Client is one user of the server's API. Every write carries
// X-Requested-By and the media type of its route, and every request tries a
// 429 again after its Retry-After. Task 10a writes it.
type Client struct {
	Base string // http://host:port
	User soak.User
	HTTP *http.Client
}

// Session is one session of the sessions route.
type Session struct{ ID, Stream, Output, Direction, TokenID, TokenKind string }

// NewClient returns a client that closes its connection after each request:
// an idle one is a descriptor and a goroutine of the server, which op-leak
// would count. Outside tests, nothing else makes a Client.
func NewClient(base string, u soak.User) *Client { panic(errPending) } // Task 10a

// Warm sends one request, so that the server remembers the login before
// several come at once.
func (c *Client) Warm(ctx context.Context) error { panic(errPending) } // Task 10a

// Get returns the status and the body of a path.
func (c *Client) Get(ctx context.Context, path string) (int, []byte, error) { panic(errPending) } // Task 10a

// PutStream writes one stream, and returns what the server applied, such as
// "created", "outputs", "live" or "rebuild".
func (c *Client) PutStream(ctx context.Context, s spec.Stream) (applied string, err error) { // Task 10a
	panic(errPending)
}

// DeleteStream deletes one stream.
func (c *Client) DeleteStream(ctx context.Context, name string) error { panic(errPending) } // Task 10a

// Config returns the config's text, its secrets masked, and its ETag.
func (c *Client) Config(ctx context.Context) (body []byte, etag string, err error) { // Task 10a
	panic(errPending)
}

// PutConfig writes the whole config if it still has the ETag, and returns
// what the server applied, by stream. A mask in body stands for the secret
// that the server holds.
func (c *Client) PutConfig(ctx context.Context, body []byte, etag string) (map[string]string, error) { // Task 10a
	panic(errPending)
}

// Reload makes the server read its config file again.
func (c *Client) Reload(ctx context.Context) error { panic(errPending) } // Task 10a

// StreamStatus returns the status of one stream.
func (c *Client) StreamStatus(ctx context.Context, name string) (soak.StreamState, error) { // Task 10a
	panic(errPending)
}

// Mint returns a play token of a stream, with an ID of the caller's.
func (c *Client) Mint(ctx context.Context, stream, id string, ttl time.Duration) (tok string, expiry time.Time, err error) { // Task 10a
	panic(errPending)
}

// PutVOD uploads one file of a VOD mount.
func (c *Client) PutVOD(ctx context.Context, mount, path string, body io.Reader) error { // Task 10a
	panic(errPending)
}

// PutAsset uploads one asset.
func (c *Client) PutAsset(ctx context.Context, name string, body []byte) error { // Task 10a
	panic(errPending)
}

// Sessions returns the live sessions, publishers included.
func (c *Client) Sessions(ctx context.Context) ([]Session, error) { panic(errPending) } // Task 10a

// Kick ends one session.
func (c *Client) Kick(ctx context.Context, id string) error { panic(errPending) } // Task 10a

// PutPolicy writes one playback policy, and returns "created", "updated" or
// "unchanged".
func (c *Client) PutPolicy(ctx context.Context, p spec.Policy) (applied string, err error) { // Task 10a
	panic(errPending)
}

// PolicyRefused returns how many plays a policy refused, by reason.
func (c *Client) PolicyRefused(ctx context.Context, code string) (map[string]uint64, error) { // Task 10a
	panic(errPending)
}

// Activate makes an input of a stream the active one and pins it, or for
// input 0 clears the pin, and returns the HTTP status: 202, or 200 when it
// was active already.
func (c *Client) Activate(ctx context.Context, stream string, input int) (int, error) { // Task 10a
	panic(errPending)
}
