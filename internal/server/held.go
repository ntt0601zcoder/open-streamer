package server

import (
	"net"
	"sync"
	"sync/atomic"
)

// heldListener is a listener whose Accept waits until it is released: the
// server it is handed to binds what else it needs and accepts nothing
// meanwhile.
type heldListener struct {
	net.Listener
	open   chan struct{} // closed by release
	closed chan struct{} // closed by Close
	once   sync.Once
	end    sync.Once
}

// hold wraps ln.
func hold(ln net.Listener) *heldListener {
	return &heldListener{Listener: ln, open: make(chan struct{}), closed: make(chan struct{})}
}

// release lets Accept through; it is idempotent.
func (h *heldListener) release() { h.once.Do(func() { close(h.open) }) }

// Accept waits for the release, then accepts; after Close it fails as a
// closed listener does.
func (h *heldListener) Accept() (net.Conn, error) {
	select {
	case <-h.open:
	case <-h.closed:
		return nil, net.ErrClosed
	}
	return h.Listener.Accept()
}

// Close closes the listener and ends a held Accept.
func (h *heldListener) Close() error {
	h.end.Do(func() { close(h.closed) })
	return h.Listener.Close()
}

// stopper runs a unit's stop once and lets every later call wait for it.
type stopper struct {
	once     sync.Once
	stopping atomic.Bool
}

// do runs f the first time, with stopping set before it.
func (st *stopper) do(f func()) {
	st.once.Do(func() {
		st.stopping.Store(true)
		f()
	})
}
