// Package token signs and verifies the play and publish tokens of Open Streamer (R-SE2).
//
// A token is text of [A-Za-z0-9._-] only, at most 121 bytes, so it needs no escaping in a URL
// query, an RTMP play path or an SRT stream ID:
//
//	token  = exp "." sig              (no id)
//	       | exp "." id "." sig
//	exp    = Unix seconds, decimal, 1 to 12 digits, no leading zero
//	id     = 1 to 64 of [A-Za-z0-9_-]
//	sig    = base64url, unpadded (43 chars), of
//	         HMAC-SHA-256(secret, "openstreamer-token-v1\n" action "\n" stream "\n" exp "\n" id)
//	action = "play" | "publish"
//
// The action and the stream are in the MAC and not in the text: a play token cannot publish, and a
// token of one stream verifies for no other. A token is valid while now < exp; there is no clock-skew
// allowance, no not-before and no maximum lifetime. The signature is decoded strictly, so one MAC has
// one text. There is no way to read a token's parts without its secret: a caller that wants to tell
// two viewers apart uses the verified Claims (Expires, ID), never the text.
//
// An operator can mint a token without the server. For stream "cam", expiry 2000000000 and no id:
//
//	printf 'openstreamer-token-v1\nplay\ncam\n2000000000\n' | openssl dgst -sha256 -hmac "$SECRET" -binary | openssl base64 -A | tr '+/' '-_' | tr -d '='
//
// and the token is "2000000000." followed by the output. With an id, the message ends with it
// ("…\n2000000000\nviewer-7", no trailing newline) and the token is "2000000000.viewer-7." followed
// by the output.
package token
