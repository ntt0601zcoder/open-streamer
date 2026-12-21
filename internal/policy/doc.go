// Package policy evaluates playback policies: the rules that admit a
// viewer to a stream that names a policy (playback_policy), and the
// policy's own play tokens, in v1's format. It is pure: no I/O, no
// goroutine and no log. A Request is judged and forgotten; nothing of it
// is kept.
//
// Compile turns the config's policies into an immutable Set. Rules judges
// a request in this order, and the first refusal is the reason: deny IP;
// the GeoIP check (a policy with a country rule and no GeoIP DB in force
// refuses everything, so a deny list never fails open); deny country,
// deny user agent; then every non-empty allow list, of IP, country, user
// agent and domain. A value the request does not carry never matches: an
// allow list refuses it, a deny list does not. IPv4 clients of a dual-stack
// listener (::ffff:a.b.c.d) are judged, and looked up, unmapped.
//
// A policy token (API contract D):
//
//	token = exp + "." + base64url_nopad(HMAC-SHA256(token_secret, stream + "|" + exp))
//	exp   = the expiry in Unix seconds, a plain decimal: 1 to 12 digits,
//	        no sign, no leading zero
//
// appended to the play URL as ?token=<token>; on SRT the query goes in the
// streamid's resource, on RTSP and RTMP in the URL query. stream is the
// stream's name, not the served rendition's. The token is valid while
// now <= exp + 60 s (Skew). The signature must be canonical unpadded
// base64url (strict decoding). The MAC is checked in constant time, and
// before the expiry. "openstreamer sign-token -config FILE -stream NAME
// -ttl DURATION -policy CODE" mints one from the file's policy secret.
package policy
