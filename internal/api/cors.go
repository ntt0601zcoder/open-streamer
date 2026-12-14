package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// CORS is server.api.cors as config.Server.Resolved gives it (R-CN5): the
// defaults filled in and every value checked and canonical, so an origin
// compares as a string. No Origins turns CORS off: no response then has a
// Vary or an Access-Control-* header. An empty Methods or Expose leaves
// its header out.
type CORS struct {
	Origins, Methods, Headers, Expose []string
	Credentials                       bool
	MaxAgeSec                         int
}

// routePreflight is the route label of a CORS preflight, answered or
// refused.
const routePreflight = "preflight"

// msgOriginRefused is the answer to a preflight from an origin that is not
// listed. It never names the origin.
const msgOriginRefused = "this origin is not in server.api.cors.origins"

// maxCORSAge is the largest max_age_sec the config takes.
const maxCORSAge = 86400

// alwaysAllowed are the request headers every preflight allows, whatever
// the config's headers hold: every protected route needs Authorization,
// and every write X-Requested-By.
var alwaysAllowed = []string{"Authorization", "X-Requested-By"}

// corsPolicy is a CORS block made ready once, by New: the origin set and
// each header's value, joined.
type corsPolicy struct {
	on          bool
	star        bool
	origins     map[string]struct{}
	methods     string // Access-Control-Allow-Methods
	headers     string // Access-Control-Allow-Headers
	expose      string // Access-Control-Expose-Headers
	maxAge      string // Access-Control-Max-Age
	credentials bool
}

// newCORSPolicy makes c ready. "*" together with credentials, which would
// let every site read the API with a login the browser holds, and a max
// age out of the config's range are errors, whatever checked c before.
func newCORSPolicy(c CORS) (corsPolicy, error) {
	if len(c.Origins) == 0 {
		return corsPolicy{}, nil
	}
	p := corsPolicy{
		on:          true,
		origins:     make(map[string]struct{}, len(c.Origins)),
		methods:     strings.Join(c.Methods, ", "),
		expose:      strings.Join(c.Expose, ", "),
		credentials: c.Credentials,
	}
	for _, o := range c.Origins {
		if o == "*" {
			p.star = true
		}
		p.origins[o] = struct{}{}
	}
	switch {
	case p.star && c.Credentials:
		return corsPolicy{}, errors.New(`api: new: cors: credentials cannot be true while origins holds "*"`)
	case c.MaxAgeSec < 0 || c.MaxAgeSec > maxCORSAge:
		return corsPolicy{}, errors.New("api: new: cors: max_age_sec: 0 to 86400")
	}
	p.maxAge = strconv.Itoa(c.MaxAgeSec)
	headers := slices.Clone(c.Headers)
	for _, a := range alwaysAllowed {
		if !slices.ContainsFunc(headers, func(h string) bool { return strings.EqualFold(h, a) }) {
			headers = append(headers, a)
		}
	}
	p.headers = strings.Join(headers, ", ")
	return p, nil
}

// allows reports whether the request is a cross-origin request from an
// origin the policy lists: exactly one non-empty Origin header, equal to a
// listed origin as a string, or any when "*" is listed.
func (p *corsPolicy) allows(r *http.Request) (string, bool) {
	vals := r.Header.Values("Origin")
	if len(vals) != 1 || vals[0] == "" {
		return "", false
	}
	if _, ok := p.origins[vals[0]]; !ok && !p.star {
		return "", false
	}
	return vals[0], true
}

// isPreflight reports whether r is a CORS preflight: an OPTIONS with
// Access-Control-Request-Method.
func isPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
}

// apply is step 0 for every request while CORS is on: Vary: Origin on
// every response, and the origin headers when the origin is allowed. It
// reports whether it is.
func (p *corsPolicy) apply(h http.Header, r *http.Request) bool {
	h.Add("Vary", "Origin")
	o, ok := p.allows(r)
	if !ok {
		return false
	}
	if p.star {
		o = "*" // never with credentials: newCORSPolicy refuses the pair
	}
	h.Set("Access-Control-Allow-Origin", o)
	if p.expose != "" {
		h.Set("Access-Control-Expose-Headers", p.expose)
	}
	if p.credentials {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	return true
}

// preflight answers a preflight, without looking at credentials: 204 with
// the preflight's headers to an allowed origin, else 403.
func (p *corsPolicy) preflight(w http.ResponseWriter, r *http.Request, allowed bool) {
	if !allowed {
		writeError(w, http.StatusForbidden, codeForbidden, msgOriginRefused, nil)
		return
	}
	h := w.Header()
	if p.methods != "" {
		h.Set("Access-Control-Allow-Methods", p.methods)
	}
	h.Set("Access-Control-Allow-Headers", p.headers)
	h.Set("Access-Control-Max-Age", p.maxAge)
	if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
		h.Set("Access-Control-Allow-Private-Network", "true")
	}
	w.WriteHeader(http.StatusNoContent)
}
