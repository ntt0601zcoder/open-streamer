package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// httpUnit is one listener of the media HTTP server, plain or HTTPS, with
// an http.Server of its own: it is replaced without the other.
type httpUnit struct {
	s     *Server
	keys  httpCfg
	bound string
	ln    net.Listener   // what the server serves: the TCP listener, or track
	track *trackListener // the HTTPS listener's raw connections; nil when plain
	srv   *http.Server
	once  sync.Once
	wg    sync.WaitGroup
	st    stopper
	drain sync.Once // what stop does once leave has closed the listener
}

// startHTTP binds addr for the sock sk and makes its server, which serves
// once the unit is released.
func (s *Server) startHTTP(c httpCfg, sk sock, addr string) (unit, error) {
	ln, err := bind(sk, addr)
	if err != nil {
		return nil, err
	}
	u := &httpUnit{s: s, keys: c, bound: ln.Addr().String(), ln: ln}
	// No ReadTimeout or WriteTimeout: either would cut the long-lived
	// HTTP-TS responses, and each handler sets its own write deadline.
	u.srv = &http.Server{
		Handler:           s.mediaH,
		ReadHeaderTimeout: s.header,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          s.httpErrorLog("https", &s.httpsFailures, u.st.stopping.Load),
	}
	if c.tls {
		u.track = newTrackListener(ln)
		u.ln = u.track
		// HTTP/1.1 only (R-S4): the empty map is how net/http is told to
		// offer no h2.
		u.srv.TLSConfig = s.store.ServerConfig()
		u.srv.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}
	}
	return u, nil
}

func (u *httpUnit) cfg() any        { return u.keys }
func (u *httpUnit) addrs() []string { return []string{u.bound} }

// release starts the Serve loop.
func (u *httpUnit) release() {
	u.once.Do(func() {
		name := "http"
		serve := func() error { return u.srv.Serve(u.ln) }
		if u.keys.tls {
			// The certificate is the TLSConfig's, so ServeTLS is given no
			// files.
			name, serve = "https", func() error { return u.srv.ServeTLS(u.ln, "", "") }
		}
		u.wg.Go(func() {
			if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) && !u.st.stopping.Load() {
				u.s.fail(fmt.Errorf("server: %s: %w", name, err))
			}
		})
	})
}

// leave closes the listener, whose port is free when it returns, and waits
// for no client: stop does.
func (u *httpUnit) leave() {
	u.st.do(func() {
		_ = u.ln.Close()
		// Every connection the loop accepted is the server's to wait for.
		u.wg.Wait()
	})
}

// stop closes the listener, lets the server finish its requests for
// shutdownWait, then closes it.
func (u *httpUnit) stop() {
	u.leave()
	u.drain.Do(func() { shutdown(context.Background(), u.srv, u.track) })
}

// rtmpUnit is the server's registrations on one listener of the process's
// RTMP registry, plain or RTMPS: the play route of its app and the
// auto-publish resolver (R-TP11). The listener is the registry's, shared
// with the listen inputs of the address, and closes with its last
// registration.
type rtmpUnit struct {
	keys rtmpCfg
	addr string
	// unplay unregisters the play route. unresolve unregisters the
	// resolver; nil in a unit that registered on the listener of the unit
	// it replaces until the commit hands it over (inherit), and in a unit
	// that handed it on.
	unplay, unresolve func()
	// from is the unit whose listener this one registered on; nil for a
	// unit with a listener of its own.
	from *rtmpUnit
	// counted is set once the listener's failed TLS handshakes were added
	// to the server's tally; guarded by tally.mu.
	counted bool
	st      stopper
}

// startRTMP registers the play server and, after it, the auto-publish
// resolver on the RTMP listener of addr, an RTMPS one when c.tls is set;
// on an error nothing stays registered. When old, the unit in force, has
// the same address key, only the app differs: the new app's play route is
// registered on old's listener, whose resolver the commit hands over, so
// the listener never closes.
//
// The resolver's unregister waits for every Resolve in flight, and a
// Resolve may wait for the manager's edit lock in StartRuntime: a unit is
// never stopped under that lock.
func (s *Server) startRTMP(c rtmpCfg, sk sock, addr string, old *rtmpUnit) (unit, error) {
	var tlsOpt *rtmpsrv.TLSOptions
	if c.tls {
		// The hook runs inside the listener's wait group: it only logs.
		tlsOpt = &rtmpsrv.TLSOptions{
			Config:  s.store.ServerConfig(),
			OnError: func(remote net.Addr, err error) { s.tlsFailed("rtmps", remote.String(), err.Error()) },
		}
	}
	if old != nil && old.keys.listen == c.listen && old.keys.tls == c.tls && old.unresolve != nil {
		_, unplay, err := registerPlay(old.addr, c.app, s.rtmpPlay, tlsOpt)
		if err != nil {
			return nil, &listenError{key: "server.rtmp.app", err: err}
		}
		return &rtmpUnit{keys: c, addr: old.addr, unplay: unplay, from: old}, nil
	}
	bound, unplay, err := registerPlay(addr, c.app, s.rtmpPlay, tlsOpt)
	if err != nil {
		return nil, listenErr(sk, err)
	}
	unresolve, err := rtmpsrv.Default.RegisterResolver(bound, s.auto.RTMP())
	if err != nil {
		unplay()
		return nil, listenErr(sk, err)
	}
	return &rtmpUnit{keys: c, addr: bound, unplay: unplay, unresolve: unresolve}, nil
}

func (u *rtmpUnit) cfg() any        { return u.keys }
func (u *rtmpUnit) addrs() []string { return []string{u.addr} }
func (u *rtmpUnit) release()        {}

// inherit takes the resolver of the unit whose listener u registered on:
// that unit's stop then leaves the listener to u. The commit calls it
// before the old unit stops.
func (u *rtmpUnit) inherit() {
	if u.from == nil {
		return
	}
	u.unresolve, u.from.unresolve = u.from.unresolve, nil
	u.from = nil
}

// stop unregisters the resolver, if the unit has it, then the play route.
func (u *rtmpUnit) stop() {
	u.st.do(func() {
		if u.unresolve != nil {
			u.unresolve()
		}
		u.unplay()
	})
}

// rtspUnit is the RTSP play server with its listeners, plain and RTSPS,
// and its UDP pair.
type rtspUnit struct {
	keys  rtspCfg
	bound []string // the plain and the TLS listener's address; "" when off
	srv   *rtspplay.Server
	lns   []*heldListener
	wg    sync.WaitGroup
	st    stopper
}

// startRTSP binds the listeners of c on at (the plain one's address, then
// the TLS one's) and serves RTSP players on the plain listener and RTSPS
// players on the TLS one with one play server; the listeners accept once
// the unit is released. With srtp every RTSPS session carries SRTP; the
// plain listener's never do. udp binds one UDP pair for the plain
// listener's sessions and, with srtp, for the RTSPS ones; without srtp
// RTSPS sessions are interleaved whatever it says. It returns once the
// pair, if any, is bound.
func (s *Server) startRTSP(c rtspCfg, socks []sock, at []string) (unit, error) {
	u := &rtspUnit{keys: c, bound: make([]string, 2)}
	var ln, tlsLn *heldListener
	if c.listen != "" {
		l, err := bind(socks[0], at[0])
		if err != nil {
			return nil, err
		}
		ln = hold(l)
		u.bound[0] = l.Addr().String()
	}
	if c.tlsListen != "" {
		l, err := bind(socks[1], at[1])
		if err != nil {
			if ln != nil {
				_ = ln.Close()
			}
			return nil, err
		}
		tlsLn = hold(l)
		u.bound[1] = l.Addr().String()
	}
	// The auto-publish service decides every ANNOUNCE and records every
	// admitted publisher (R-TP13).
	opt := rtspplay.Options{App: c.app, Sessions: s.sessions, Announce: s.auto.Announce, Record: s.auto.Recorder(), Logger: s.log}
	if tlsLn != nil {
		// The hook runs in the connection's goroutine: it only logs.
		opt.Server.TLSError = func(remote net.Addr, err error) { s.tlsFailed("rtsps", remote.String(), err.Error()) }
		opt.Server.SRTP = c.srtp
	}
	opt.Server.UDPHost = rtspUDPHost(c)
	u.srv = rtspplay.New(s.lookup(stream.OutRTSP), opt)
	// The loops in the order they start: the first binds the UDP pair.
	type loop struct {
		name  string
		sk    sock
		ln    *heldListener
		serve func() error
	}
	var loops []loop
	if ln != nil {
		loops = append(loops, loop{"rtsp", socks[0], ln, func() error { return u.srv.Serve(ln) }})
	}
	if tlsLn != nil {
		cfg := s.store.ServerConfig()
		loops = append(loops, loop{"rtsps", socks[1], tlsLn, func() error { return u.srv.ServeTLS(tlsLn, cfg) }})
	}
	for i, l := range loops {
		u.lns = append(u.lns, l.ln)
		served := make(chan error, 1)
		go func() { served <- l.serve() }()
		if i == 0 && opt.Server.UDPHost != "" {
			// Serve binds the pair before it accepts; wait for it so that a
			// bind failure is the start's error.
			if ended, err := waitUDP(u.srv.UDPPorts, served, rtspUDPWait); err != nil {
				// Serve has returned, or returns for this Close. A Serve that
				// failed to bind the pair has not taken its listener: every
				// listener is closed here.
				_ = u.srv.Close()
				for _, l := range loops {
					_ = l.ln.Close()
				}
				if !ended {
					<-served
				}
				return nil, &listenError{key: "server.rtsp.udp", err: fmt.Errorf("the UDP pair cannot be bound: %w", err)}
			}
		}
		u.wg.Go(func() {
			if err := serveErr(<-served); err != nil && !u.st.stopping.Load() {
				s.fail(fmt.Errorf("server: %s: %w", l.name, err))
			}
		})
	}
	if c.srtp {
		s.log.Info("server: rtsp: srtp is on: RTSPS sessions carry SRTP with SDES keys; a player that speaks only MIKEY cannot play them")
	}
	return u, nil
}

func (u *rtspUnit) cfg() any        { return u.keys }
func (u *rtspUnit) addrs() []string { return u.bound }

// release lets both listeners accept.
func (u *rtspUnit) release() {
	for _, l := range u.lns {
		l.release()
	}
}

// stop closes the server, which ends its sessions, and waits for its
// loops.
func (u *rtspUnit) stop() {
	u.st.do(func() {
		_ = u.srv.Close()
		// A Serve that had not taken its listener when Close ran returns
		// without closing it: Close closes only the listeners Serve has
		// registered. A held Accept ends with its listener.
		for _, l := range u.lns {
			_ = l.Close()
		}
		u.wg.Wait()
	})
}

// rtspUDPHost is where the RTSP server binds its UDP pair, or "" for no
// pair (R-P6): with server.rtsp.udp, on the plain listener's host when it
// is on, else on the TLS listener's when srtp is on; an empty host is
// 0.0.0.0, every interface. Config validation makes the two hosts equal
// when udp, srtp and both listeners are set.
func rtspUDPHost(c rtspCfg) string {
	var listen string
	switch {
	case !c.udp:
		return ""
	case c.listen != "":
		listen = c.listen
	case c.tlsListen != "" && c.srtp:
		listen = c.tlsListen
	default:
		return ""
	}
	host, _, _ := net.SplitHostPort(listen)
	if host == "" {
		host = "0.0.0.0" // every interface
	}
	return host
}

// srtUnit is the SRT server on its listener.
type srtUnit struct {
	s     *Server
	keys  srtCfg
	bound string
	srv   *srtout.Server
	once  sync.Once
	wg    sync.WaitGroup
	st    stopper
}

// startSRT binds addr and makes the SRT server of c, which answers
// connection requests once the unit is released.
func (s *Server) startSRT(c srtCfg, sk sock, addr string) (unit, error) {
	srv := srtout.New(nil, srtout.Options{
		App:      c.app,
		Latency:  time.Duration(c.latencyMS) * time.Millisecond,
		Secure:   s.secureSRT,
		Sessions: s.sessions,
		Logger:   s.log,
		Publish:  s.auto.SRT(), // m=publish and publish: stream IDs (R-TP12)
	})
	if err := srv.Listen(addr); err != nil {
		return nil, listenErr(sk, err)
	}
	return &srtUnit{s: s, keys: c, bound: srv.Addr().String(), srv: srv}, nil
}

func (u *srtUnit) cfg() any        { return u.keys }
func (u *srtUnit) addrs() []string { return []string{u.bound} }

// release starts the Serve loop.
func (u *srtUnit) release() {
	u.once.Do(func() {
		u.wg.Go(func() {
			if err := u.srv.Serve(); err != nil && !errors.Is(err, srtout.ErrServerClosed) && !u.st.stopping.Load() {
				u.s.fail(fmt.Errorf("server: srt: %w", err))
			}
		})
	})
}

// stop closes the server, which ends its connections, and waits for its
// loop.
func (u *srtUnit) stop() {
	u.st.do(func() {
		_ = u.srv.Close()
		// A loop that a release starts from now on ends at once.
		u.once.Do(func() {})
		u.wg.Wait()
	})
}
