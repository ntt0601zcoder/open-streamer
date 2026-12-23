#!/bin/sh
# The release's body (R-RL8), for the server. Run from the repository root.
#
# usage: sh scripts/release/notes.sh TAG
#   TAG     vMAJOR.MINOR.PATCH
# reads:  internal/console/console.lock (the first "version" and "sha256"
#         lines), scripts/release/platforms.txt (the names, judged as
#         release_assets judges them), scripts/ffmpeg-dev.sh (its line
#         release=, and the two asset= lines, tab-indented in its case on
#         the architecture under amd64) and arm64))
# stdout: the notes, in Markdown: the version, the embedded console's
#         version and sha256, what each archive holds, the platforms, the
#         FFmpeg build of the Linux archives, what was tested, and how to
#         check a download with SHA256SUMS
# exit:   1 refused, one line "release: ..." on stderr; 2 usage
set -eu
LC_ALL=C
export LC_ALL

usage='usage: sh scripts/release/notes.sh TAG'
if [ "$#" -ne 1 ] || [ -z "$1" ]; then
	echo "$usage" >&2
	exit 2
fi
tag=$1

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$here/lib.sh"
. "$here/repo.sh"

is_final "$tag" || fail 'the version is not vMAJOR.MINOR.PATCH'

# The lock is read as ci.yml and repo.sh read it.
lock=internal/console/console.lock
cv=$(awk '$1 == "version" { print $2; exit }' "$lock" 2>/dev/null) || cv=''
is_final "$cv" || fail 'console.lock does not pin a release'
csum=$(awk '$1 == "sha256" { print $2; exit }' "$lock" 2>/dev/null) || csum=''
printf '%s\n' "$csum" | grep -Eqx '[0-9a-f]{64}' || fail 'console.lock has no sha256'

release_assets "$tag" >/dev/null
platforms=$(awk '{ printf "%s`%s`", (NR > 1 ? ", " : ""), $1 } END { print "" }' scripts/release/platforms.txt)

# "release=<name>" at the start of a line, and each "\tasset=<file>" under
# the last "amd64)" or "arm64)" label before it. Each value is one word of
# [A-Za-z0-9._+-]: it is printed inside backquotes.
ff=$(awk '
	/^release=/ && rel == "" { rel = substr($0, 9) }
	/^[ \t]*[a-z0-9]+\)/ { arch = $0; sub(/^[ \t]*/, "", arch); sub(/\).*/, "", arch) }
	/^\t+asset=/ {
		a = $0
		sub(/^\t+asset=/, "", a)
		if (arch == "amd64") { amd64 = amd64 "|" a; n64++ }
		if (arch == "arm64") { arm64 = arm64 "|" a; narm++ }
	}
	END {
		ok = "^[A-Za-z0-9._+-]+$"
		if (rel !~ ok || n64 != 1 || narm != 1) exit 1
		amd64 = substr(amd64, 2)
		arm64 = substr(arm64, 2)
		if (amd64 !~ ok || arm64 !~ ok) exit 1
		print rel, amd64, arm64
	}
' scripts/ffmpeg-dev.sh 2>/dev/null) || ff=''
[ -n "$ff" ] || fail 'scripts/ffmpeg-dev.sh does not name the FFmpeg build of amd64 and arm64'
ff_release=${ff%% *}
ff=${ff#* }
ff_amd64=${ff%% *}
ff_arm64=${ff#* }

cat <<EOF
Open Streamer $tag.

It embeds the console $cv, whose site tarball has the sha256 \`$csum\`.

## The archives

One archive per platform: \`open-streamer-$tag-<platform>.tar.gz\`, or \`.zip\` on Windows. Each holds one directory, \`open-streamer-$tag-<platform>/\`, with \`openstreamer\` (\`openstreamer.exe\` on Windows), \`openstreamer.example.yaml\`, \`LICENSE\`, the licences of the Go modules in its programs and of Go in \`LICENSE-go/\`, and those that the console ships in \`LICENSE-console/\`.

Only \`linux-amd64\` and \`linux-arm64\` carry the transcoder: \`ostranscoder\` beside \`openstreamer\`, the FFmpeg libraries it needs in \`lib/\`, their licences in \`LICENSE-ffmpeg/\` and \`LICENSE-libraries/\`, and \`LICENSE-dejavu\`. It runs with glibc 2.39 or later and needs no setting. On every other platform a stream with renditions or thumbnails cannot run; passthrough streams can.

The platforms: $platforms.

## FFmpeg

The libraries of the Linux archives are FFmpeg-Builds' GPL shared build, from its release \`$ff_release\`:

- amd64: \`$ff_amd64\`
- arm64: \`$ff_arm64\`

## What was tested

- \`linux-amd64\`: the whole test suite with the race detector, the peer tools, the transcoder's own tests and the console's smoke test. The release \`openstreamer\` printed its version, and the archive's \`ostranscoder\` ran from the unpacked archive.
- \`linux-arm64\`: the transcoder's tests and its end-to-end tests, natively. The release \`openstreamer\` is cross-compiled and was not run.
- Every other platform: compiled, never run.

## Checking a download

In the directory that holds \`SHA256SUMS\` and the archives you downloaded:

    sha256sum -c --ignore-missing SHA256SUMS
EOF
