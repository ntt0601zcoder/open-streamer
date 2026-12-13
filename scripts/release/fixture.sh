# scripts/release/fixture.sh: the server's version source for the tests,
# sourced by testlib.sh.
#
#   fixture V       VERSION holding V and a newline, and
#                   internal/console/console.lock pinning ${LOCK:-v2.0.0}
#                   (its version line and three more, as osconsolesync
#                   writes them)
#   fixture_raw TEXT
#                   VERSION holding TEXT and a newline (printf '%s\n'); the
#                   lock is left as it is
#
# LOCK is read here, so set it with testlib.sh's env_set and clear it with
# env_clear: never as an assignment in front of the call.

fixture() {
	printf '%s\n' "$1" >VERSION
	mkdir -p internal/console
	printf 'version %s\nurl %s\nsha256 %s\ntree %s\n' "${LOCK:-v2.0.0}" \
		https://example.invalid/open-streamer-console-site.tar.gz \
		aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
		bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb \
		>internal/console/console.lock
}

fixture_raw() {
	printf '%s\n' "$1" >VERSION
}
