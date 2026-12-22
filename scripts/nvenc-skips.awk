# Reads the output of go test -v of one package and prints a line for each
# skipped test, subtests included: "tolerated NAME: REASON" when the reason,
# the last thing the test logged, is that this GPU has no NVENC encoder of a
# codec (testpeer.NVENCCodec's words), or that it has what a test of its lack
# needs (testpeer.SkipGPUEncodes's), and "refused NAME: REASON" otherwise.
# scripts/test-nvenc.sh fails on a refused skip.
# internal/testpeer's TestNVENCSkipsScript tests it.
#
# Usage: awk -f scripts/nvenc-skips.awk LOG

# The test that the log lines after this one belong to.
/^=== (RUN|PAUSE|CONT|NAME) / { test = $3; next }

/^ +[^ :]+\.go:[0-9]+: / {
	sub(/^ +[^ :]+\.go:[0-9]+: /, "")
	why[test] = $0
	next
}

/--- SKIP/ {
	name = $0
	sub(/^.*--- SKIP:? */, "", name)
	sub(/ .*$/, "", name)
	reason = (name in why) ? why[name] : "no reason logged"
	verdict = reason ~ /^this GPU (has no (h264|h265|av1) NVENC|encodes (h264|h265|av1)( [^:]*)? on NVENC): / ? "tolerated" : "refused"
	print verdict " " name ": " reason
}
