#!/bin/sh
# Tests scripts/release/archives.sh, notes.sh and build.sh (R-RL7, R-RL8,
# R-RL12) on fixture files. The build rows put a stand-in for go first on
# PATH, so the whole build.sh runs without compiling; CI's vet job compiles
# every platform (build.sh --compile-only) and the release run's build job
# runs the real build.
#
# usage: sh scripts/release/build.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

F1='release: the version is not vMAJOR.MINOR.PATCH'
# 2025-12-08 00:00 UTC.
EPOCH=1765152000
B64=$(printf '%064d' 0 | tr 0 b)
ROOT=$(CDPATH='' cd -- "$SCRIPTS/../.." && pwd)
LIST_ERR='release: the built assets are not the expected list'
STAGE_ODD='release: the stage holds a symlink or a special file'
STAGE_TOP="release: the stage holds something that is not a platform's directory"
nl='
'
env_clear SOURCE_DATE_EPOCH LD_LIBRARY_PATH GOARM GOAMD64

# run CMD...: runs CMD and sets CODE, OUT and ERR, as testlib.sh's plan does.
run() {
	if "$@" >"$T/run.out" 2>"$T/run.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/run.out")
	ERR=$(cat "$T/run.err")
}

# is_host_amd64: status 0 on a linux/amd64 host, where build.sh runs the
# linux-amd64 openstreamer and the archive's ostranscoder.
is_host_amd64() {
	[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ]
}

# check NAME CONDITION-STATUS DETAIL: ok when the previous command succeeded.
check() {
	if [ "$2" = 0 ]; then
		ok "$1"
	else
		bad "$1" "$3"
	fi
}

# ---------------------------------------------------------------- assets

got_assets=$(
	cd "$ROOT" || exit 1
	. "$SCRIPTS/lib.sh"
	. "$SCRIPTS/repo.sh"
	release_assets v2.0.1
)
n_platforms=$(wc -l <"$SCRIPTS/platforms.txt" | tr -d ' ')
if [ "$(printf '%s\n' "$got_assets" | head -n 1)" = SHA256SUMS ] &&
	[ "$(printf '%s\n' "$got_assets" | wc -l | tr -d ' ')" = $((n_platforms + 1)) ] &&
	printf '%s\n' "$got_assets" | grep -qx 'open-streamer-v2[.]0[.]1-linux-amd64[.]tar[.]gz' &&
	printf '%s\n' "$got_assets" | grep -qx 'open-streamer-v2[.]0[.]1-windows-amd64[.]zip' &&
	! printf '%s\n' "$got_assets" | grep -q 'windows-.*[.]tar[.]gz' &&
	printf '%s\n' "$got_assets" | LC_ALL=C sort -c 2>/dev/null; then
	ok assets
else
	bad assets "[$got_assets]"
fi

# ---------------------------------------------------------------- archives.sh

# stage3: T/stage with linux-amd64/, darwin-arm64/ and windows-amd64/, each
# file with its own mode and its own mtime.
stage3() {
	cd "$T" || exit 1
	rm -rf "${T:?}/stage"
	s=$T/stage/linux-amd64
	mkdir -p "$s/lib" "$s/LICENSE-ffmpeg" "$s/LICENSE-libraries/x264" "$T/stage/darwin-arm64" "$T/stage/windows-amd64"
	printf '#!/bin/sh\necho openstreamer\n' >"$s/openstreamer"
	chmod 0700 "$s/openstreamer"
	echo licence >"$s/LICENSE"
	chmod 0600 "$s/LICENSE"
	echo 'version: 1' >"$s/openstreamer.example.yaml"
	printf '#!/bin/sh\necho ostranscoder\n' >"$s/ostranscoder"
	chmod 0755 "$s/ostranscoder"
	echo lib >"$s/lib/libx.so.1"
	echo copying >"$s/LICENSE-ffmpeg/COPYING"
	echo x264 >"$s/LICENSE-libraries/x264/COPYING"
	echo dejavu >"$s/LICENSE-dejavu"
	s=$T/stage/darwin-arm64
	printf '#!/bin/sh\necho darwin\n' >"$s/openstreamer"
	# Only the group may execute it: it still gets 0755.
	chmod 0654 "$s/openstreamer"
	echo licence >"$s/LICENSE"
	echo 'version: 1' >"$s/openstreamer.example.yaml"
	chmod 0664 "$s/openstreamer.example.yaml"
	s=$T/stage/windows-amd64
	# Made in reverse order, so that the order of the directory is not the
	# sorted one.
	echo exe >"$s/openstreamer.exe"
	chmod 0711 "$s/openstreamer.exe"
	echo 'version: 1' >"$s/openstreamer.example.yaml"
	echo licence >"$s/LICENSE"
	chmod 0600 "$s/LICENSE"
	i=0
	for f in $(cd "$T/stage" && find . -type f | LC_ALL=C sort); do
		i=$((i + 1))
		touch -d "@$((1700000000 + i * 3600))" "$T/stage/$f"
	done
}

# archives ARGS...: runs archives.sh ARGS with SOURCE_DATE_EPOCH set.
archives() {
	run env SOURCE_DATE_EPOCH="$EPOCH" sh "$SCRIPTS/archives.sh" "$@"
}

L=open-streamer-v2.0.1-linux-amd64
D=open-streamer-v2.0.1-darwin-arm64
W=open-streamer-v2.0.1-windows-amd64

stage3
archives v2.0.1 "$T/stage" "$T/d1"
want archives-ok 0 '' ''
got=$(cd "$T/d1" && LC_ALL=C ls -A) || got=""
check names "$([ "$got" = "$D.tar.gz$nl$L.tar.gz$nl$W.zip" ] && echo 0 || echo 1)" "[$got]"

one_top=0
for n in "$L" "$D"; do
	tar -tzf "$T/d1/$n.tar.gz" >"$T/list" || one_top=1
	if grep -v "^$n/" "$T/list" >/dev/null; then
		one_top=1
	fi
done
unzip -Z1 "$T/d1/$W.zip" >"$T/list" || one_top=1
if grep -v "^$W/" "$T/list" >/dev/null; then
	one_top=1
fi
check one-top-dir "$one_top" "an entry is outside its directory"

# The listing of tar -tv as "mode owner date time name", one line each.
tar_list() {
	TZ=UTC tar -tvzf "$1" | awk '{ print $1, $2, $4, $5, $6 }'
}
want_linux="drwxr-xr-x 0/0 2025-12-08 00:00 $L/
-rw-r--r-- 0/0 2025-12-08 00:00 $L/LICENSE
-rw-r--r-- 0/0 2025-12-08 00:00 $L/LICENSE-dejavu
drwxr-xr-x 0/0 2025-12-08 00:00 $L/LICENSE-ffmpeg/
-rw-r--r-- 0/0 2025-12-08 00:00 $L/LICENSE-ffmpeg/COPYING
drwxr-xr-x 0/0 2025-12-08 00:00 $L/LICENSE-libraries/
drwxr-xr-x 0/0 2025-12-08 00:00 $L/LICENSE-libraries/x264/
-rw-r--r-- 0/0 2025-12-08 00:00 $L/LICENSE-libraries/x264/COPYING
drwxr-xr-x 0/0 2025-12-08 00:00 $L/lib/
-rw-r--r-- 0/0 2025-12-08 00:00 $L/lib/libx.so.1
-rwxr-xr-x 0/0 2025-12-08 00:00 $L/openstreamer
-rw-r--r-- 0/0 2025-12-08 00:00 $L/openstreamer.example.yaml
-rwxr-xr-x 0/0 2025-12-08 00:00 $L/ostranscoder"
got=$(tar_list "$T/d1/$L.tar.gz")
check linux-content "$([ "$got" = "$want_linux" ] && echo 0 || echo 1)" "
  got:  [$got]
  want: [$want_linux]"

want_darwin="drwxr-xr-x 0/0 2025-12-08 00:00 $D/
-rw-r--r-- 0/0 2025-12-08 00:00 $D/LICENSE
-rwxr-xr-x 0/0 2025-12-08 00:00 $D/openstreamer
-rw-r--r-- 0/0 2025-12-08 00:00 $D/openstreamer.example.yaml"
got=$(tar_list "$T/d1/$D.tar.gz")
check darwin-content "$([ "$got" = "$want_darwin" ] && echo 0 || echo 1)" "
  got:  [$got]
  want: [$want_darwin]"

# The zip: files only, sorted bytewise, the modes of the rule, the date in
# UTC, no extra field (zip -X).
want_zip="-rw-r--r-- 20251208.000000 $W/LICENSE
-rw-r--r-- 20251208.000000 $W/openstreamer.example.yaml
-rwxr-xr-x 20251208.000000 $W/openstreamer.exe"
got=$(TZ=UTC unzip -Z -T "$T/d1/$W.zip" | awk '$1 ~ /^-/ { print $1, $7, $8 }')
check windows-content "$([ "$got" = "$want_zip" ] && echo 0 || echo 1)" "
  got:  [$got]
  want: [$want_zip]"
got=$(TZ=UTC unzip -Z -v "$T/d1/$W.zip" | grep -c 'extra field' || true)
got_len=$(TZ=UTC unzip -Z -v "$T/d1/$W.zip" | grep -c 'length of extra field: *0 bytes' || true)
check windows-no-extra "$([ "$got" = 3 ] && [ "$got_len" = 3 ] && echo 0 || echo 1)" "[$got $got_len]"

# Two runs over one input give the same bytes, whatever the staged files'
# mtimes and the caller's umask.
find "$T/stage" -exec touch {} +
(umask 077 && env SOURCE_DATE_EPOCH="$EPOCH" sh "$SCRIPTS/archives.sh" v2.0.1 "$T/stage" "$T/d2") >/dev/null 2>&1 || true
same=0
for f in "$L.tar.gz" "$D.tar.gz" "$W.zip"; do
	a=$(sha256sum <"$T/d1/$f") || same=1
	b=$(sha256sum <"$T/d2/$f" 2>/dev/null) || same=1
	[ "$a" = "$b" ] || same=1
done
check deterministic "$same" "the second run differs"

# An archive left in DIST is replaced, never updated.
stage3
mkdir -p "$T/d3/$W"
echo junk >"$T/d3/$W/junk"
(cd "$T/d3" && zip -q -X "$W.zip" "$W/junk")
rm -rf "${T:?}/d3/$W"
archives v2.0.1 "$T/stage" "$T/d3"
check stale-zip "$([ "$CODE" = 0 ] && cmp -s "$T/d1/$W.zip" "$T/d3/$W.zip" && echo 0 || echo 1)" "code $CODE [$ERR]"

# A relative STAGE and DIST, from the stage's parent.
stage3
cd "$T" || exit 1
archives v2.0.1 stage d4
check relative "$([ "$CODE" = 0 ] && cmp -s "$T/d1/$L.tar.gz" "$T/d4/$L.tar.gz" &&
	cmp -s "$T/d1/$W.zip" "$T/d4/$W.zip" && echo 0 || echo 1)" "code $CODE [$ERR]"

stage3
run sh "$SCRIPTS/archives.sh" v2.0.1 "$T/stage" "$T/d5"
want no-epoch 1 '' 'release: SOURCE_DATE_EPOCH is not set'
for row in 'empty|' 'text|yesterday' 'negative|-1' 'at|@1765152000'; do
	run env SOURCE_DATE_EPOCH="${row#*|}" sh "$SCRIPTS/archives.sh" v2.0.1 "$T/stage" "$T/d5"
	if [ "${row%%|*}" = empty ]; then
		want "epoch-${row%%|*}" 1 '' 'release: SOURCE_DATE_EPOCH is not set'
	else
		want "epoch-${row%%|*}" 1 '' 'release: SOURCE_DATE_EPOCH is not a number of seconds'
	fi
done

stage3
ln -s LICENSE "$T/stage/darwin-arm64/link"
archives v2.0.1 "$T/stage" "$T/d5"
want symlink 1 '' "$STAGE_ODD"
stage3
ln -s "$T/stage/linux-amd64/lib" "$T/stage/darwin-arm64/lib"
archives v2.0.1 "$T/stage" "$T/d5"
want symlink-dir 1 '' "$STAGE_ODD"
stage3
mkfifo "$T/stage/linux-amd64/fifo"
archives v2.0.1 "$T/stage" "$T/d5"
want special 1 '' "$STAGE_ODD"
stage3
ln -s "$T/stage" "$T/stage-link"
archives v2.0.1 "$T/stage-link" "$T/d5"
want stage-symlink 1 '' 'release: the stage is not a directory'
rm -f "$T/stage-link"
check refused-writes-nothing "$([ ! -e "$T/d5" ] && echo 0 || echo 1)" "DIST was made"

stage3
echo x >"$T/stage/README"
archives v2.0.1 "$T/stage" "$T/d5"
want stage-top-file 1 '' "$STAGE_TOP"
for row in 'upper|Linux-amd64' 'one-part|linux' 'underscore|linux_amd64' 'hidden|.linux-amd64' 'three-parts|linux-amd64-x'; do
	stage3
	mkdir "$T/stage/${row#*|}"
	archives v2.0.1 "$T/stage" "$T/d5"
	want "stage-name-${row%%|*}" 1 '' "$STAGE_TOP"
done
stage3
echo x >"$T/stage/linux-amd64/a b"
archives v2.0.1 "$T/stage" "$T/d5"
want stage-file-name 1 '' 'release: the stage holds a file name outside [A-Za-z0-9._+-]'
stage3
echo x >"$T/stage/linux-amd64/lib/a
b"
archives v2.0.1 "$T/stage" "$T/d5"
want stage-file-newline 1 '' 'release: the stage holds a file name outside [A-Za-z0-9._+-]'

rm -rf "${T:?}/stage"
mkdir "$T/stage"
archives v2.0.1 "$T/stage" "$T/d5"
want stage-empty 1 '' 'release: the stage holds no platform'
archives v2.0.1 "$T/nosuch" "$T/d5"
want stage-missing 1 '' 'release: the stage is not a directory'
check refused-writes-nothing-2 "$([ ! -e "$T/d5" ] && echo 0 || echo 1)" "DIST was made"

# A DIST that cannot be written: rm -f of a missing archive succeeds there,
# so gzip's redirection is the first to fail, and the shell's message for
# it (it names the path) is not shown. build.sh refuses such an OUT/dist
# first; archives.sh is its own entry point.
stage3
mkdir -p "$T/d6"
chmod 0500 "$T/d6"
if [ -w "$T/d6" ]; then
	ok 'archives-dist-unwritable (skipped: root writes to a 0500 directory)'
else
	archives v2.0.1 "$T/stage" "$T/d6"
	want archives-dist-unwritable 1 '' 'release: the archive of darwin-arm64 cannot be written'
fi
chmod 0700 "$T/d6"

stage3
archives v2.0 "$T/stage" "$T/d5"
want archives-bad-tag 1 '' "$F1"
archives v2.0.1 "$T/stage"
want archives-usage 2 '' 'usage: sh scripts/release/archives.sh TAG STAGE DIST'
for row in 'tag|' 'stage|x' 'dist|x'; do
	case ${row%%|*} in
	tag) archives '' "$T/stage" "$T/d5" ;;
	stage) archives v2.0.1 '' "$T/d5" ;;
	dist) archives v2.0.1 "$T/stage" '' ;;
	esac
	want "archives-usage-empty-${row%%|*}" 2 '' 'usage: sh scripts/release/archives.sh TAG STAGE DIST'
done

# A work directory that cannot be made is refused without mktemp's text.
stage3
run env SOURCE_DATE_EPOCH="$EPOCH" TMPDIR="$T/nosuch" sh "$SCRIPTS/archives.sh" v2.0.1 "$T/stage" "$T/d6"
want archives-no-tmp 1 '' 'release: a work directory cannot be made'

# tar failing is a refusal, even when gzip, at the other end of the pipe,
# succeeds: a stand-in tar that writes nothing and exits 2.
stage3
mkdir -p "$T/bintar"
printf '#!/bin/sh\nexit 2\n' >"$T/bintar/tar"
chmod 0755 "$T/bintar/tar"
run env SOURCE_DATE_EPOCH="$EPOCH" PATH="$T/bintar:$PATH" sh "$SCRIPTS/archives.sh" v2.0.1 "$T/stage" "$T/d7"
want archives-tar-fails 1 '' 'release: the archive of darwin-arm64 cannot be written'

# Its work directory is removed.
mkdir -p "$T/tmp"
stage3
run env SOURCE_DATE_EPOCH="$EPOCH" TMPDIR="$T/tmp" sh "$SCRIPTS/archives.sh" v2.0.1 "$T/stage" "$T/d6"
check archives-clean "$([ "$CODE" = 0 ] && [ -z "$(ls -A "$T/tmp")" ] && echo 0 || echo 1)" "code $CODE [$(ls -A "$T/tmp")]"

# ---------------------------------------------------------------- notes.sh

# notes_dir: T/n holding a fixture console.lock, a two-line platforms.txt and
# an ffmpeg-dev.sh whose case on the architecture holds tab-indented asset=
# lines; cwd = T/n.
notes_dir() {
	cd "$T" || exit 1
	rm -rf "${T:?}/n"
	mkdir -p "$T/n/internal/console" "$T/n/scripts/release"
	cd "$T/n" || exit 1
	printf 'version v2.0.0\nurl https://example.invalid/x.tar.gz\nsha256 %s\ntree %s\n' "$B64" "$(printf '%064d' 0 | tr 0 c)" \
		>internal/console/console.lock
	printf 'linux-amd64 linux amd64\nwindows-amd64 windows amd64\n' >scripts/release/platforms.txt
	# shellcheck disable=SC2016 # the $ is for the fixture script, not for printf
	printf '#!/bin/sh\nset -eu\n\nrelease=autobuild-X\ncase $1 in\namd64)\n\tasset=ff-amd64.tar.xz\n\tsum=1\n\t;;\narm64)\n\tasset=ff-arm64.tar.xz\n\tsum=2\n\t;;\nesac\nurl=https://example.invalid/$release/$asset\n' \
		>scripts/ffmpeg-dev.sh
}

NOTES="Open Streamer v2.0.1.

It embeds the console v2.0.0, whose site tarball has the sha256 \`$B64\`.

## The archives

One archive per platform: \`open-streamer-v2.0.1-<platform>.tar.gz\`, or \`.zip\` on Windows. Each holds one directory, \`open-streamer-v2.0.1-<platform>/\`, with \`openstreamer\` (\`openstreamer.exe\` on Windows), \`openstreamer.example.yaml\`, \`LICENSE\`, the licences of the Go modules in its programs and of Go in \`LICENSE-go/\`, and those that the console ships in \`LICENSE-console/\`.

Only \`linux-amd64\` and \`linux-arm64\` carry the transcoder: \`ostranscoder\` beside \`openstreamer\`, the FFmpeg libraries it needs in \`lib/\`, their licences in \`LICENSE-ffmpeg/\` and \`LICENSE-libraries/\`, and \`LICENSE-dejavu\`. It runs with glibc 2.39 or later and needs no setting. On every other platform a stream with renditions or thumbnails cannot run; passthrough streams can.

The platforms: \`linux-amd64\`, \`windows-amd64\`.

## FFmpeg

The libraries of the Linux archives are FFmpeg-Builds' GPL shared build, from its release \`autobuild-X\`:

- amd64: \`ff-amd64.tar.xz\`
- arm64: \`ff-arm64.tar.xz\`

## What was tested

- \`linux-amd64\`: the whole test suite with the race detector, the peer tools, the transcoder's own tests and the console's smoke test. The release \`openstreamer\` printed its version, and the archive's \`ostranscoder\` ran from the unpacked archive.
- \`linux-arm64\`: the transcoder's tests and its end-to-end tests, natively. The release \`openstreamer\` is cross-compiled and was not run.
- Every other platform: compiled, never run.

## Checking a download

In the directory that holds \`SHA256SUMS\` and the archives you downloaded:

    sha256sum -c --ignore-missing SHA256SUMS"

notes_dir
run sh "$SCRIPTS/notes.sh" v2.0.1
printf '%s\n' "$NOTES" >"$T/want.out"
if [ "$CODE" = 0 ] && [ -z "$ERR" ] && cmp -s "$T/run.out" "$T/want.out"; then
	ok notes-text
else
	bad notes-text "
  code: $CODE
  stdout: [$OUT]
  stderr: [$ERR]"
fi
# The plan's assertions, one by one.
notes_has=0
# shellcheck disable=SC2016 # backquotes of Markdown, not a command
for s in 'Open Streamer v2.0.1' 'console v2.0.0' "$B64" autobuild-X 'sha256sum -c' \
	'Only `linux-amd64` and `linux-arm64` carry the transcoder'; do
	grep -qF -- "$s" "$T/run.out" || notes_has=1
done
grep 'amd64' "$T/run.out" | grep -qF 'ff-amd64.tar.xz' || notes_has=1
grep 'arm64' "$T/run.out" | grep -qF 'ff-arm64.tar.xz' || notes_has=1
grep -F 'ff-amd64.tar.xz' "$T/run.out" | grep -qF 'arm64' && notes_has=1
grep -F 'ff-arm64.tar.xz' "$T/run.out" | grep -qF 'amd64' && notes_has=1
check notes "$notes_has" "[$OUT]"

# The real files of this repository give notes too.
run sh -c 'cd "$1" && sh "$2/notes.sh" v2.0.1' sh "$ROOT" "$SCRIPTS"
real_ok=0
[ "$CODE" = 0 ] && [ -z "$ERR" ] || real_ok=1
real_asset=$(awk '/^\tasset=.*linux64-/ { sub(/^\tasset=/, ""); print }' "$ROOT/scripts/ffmpeg-dev.sh")
real_release=$(awk '/^release=/ { sub(/^release=/, ""); print; exit }' "$ROOT/scripts/ffmpeg-dev.sh")
[ -n "$real_asset" ] && [ -n "$real_release" ] || real_ok=1
grep -qxF -- "- amd64: \`$real_asset\`" "$T/run.out" || real_ok=1
grep -qF -- "release \`$real_release\`" "$T/run.out" || real_ok=1
grep -qF -- "console $(awk '$1 == "version" { print $2; exit }' "$ROOT/internal/console/console.lock")," "$T/run.out" || real_ok=1
# shellcheck disable=SC2016 # backquotes of Markdown, not a command
grep -qF -- '`linux-armv6`' "$T/run.out" || real_ok=1
check notes-real "$real_ok" "code $CODE [$ERR]"

notes_dir
rm internal/console/console.lock
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-no-lock 1 '' 'release: console.lock does not pin a release'
for row in 'dev|dev' 'rc|v2.0.1-rc.1' 'empty|'; do
	notes_dir
	printf 'version %s\nsha256 %s\n' "${row#*|}" "$B64" >internal/console/console.lock
	run sh "$SCRIPTS/notes.sh" v2.0.1
	want "notes-lock-${row%%|*}" 1 '' 'release: console.lock does not pin a release'
done
for row in 'none|' 'short|bbb' 'upper|BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB' "long|${B64}b"; do
	notes_dir
	if [ -n "${row#*|}" ]; then
		printf 'version v2.0.0\nsha256 %s\n' "${row#*|}" >internal/console/console.lock
	else
		printf 'version v2.0.0\n' >internal/console/console.lock
	fi
	run sh "$SCRIPTS/notes.sh" v2.0.1
	want "notes-lock-sha-${row%%|*}" 1 '' 'release: console.lock has no sha256'
done

FF_ERR='release: scripts/ffmpeg-dev.sh does not name the FFmpeg build of amd64 and arm64'
notes_dir
rm scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-no-ffmpeg 1 '' "$FF_ERR"
notes_dir
sed '/^release=/d' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-no-release 1 '' "$FF_ERR"
notes_dir
sed '/ff-arm64/d' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-no-arm64 1 '' "$FF_ERR"
notes_dir
sed 's/^arm64)/riscv64)/' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-arm64-unlabelled 1 '' "$FF_ERR"
notes_dir
awk '{ print } /^\tasset=ff-amd64/ { print "\tasset=ff-two.tar.xz" }' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-two-amd64 1 '' "$FF_ERR"
notes_dir
sed 's/^release=.*/release=a`b/' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-release-chars 1 '' "$FF_ERR"
notes_dir
sed 's/=ff-arm64[.]tar[.]xz$/=ff-arm64;x.tar.xz/' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-asset-chars 1 '' "$FF_ERR"
# Only a tab-indented asset= line is an asset: not a comment, not one at the
# start of a line.
notes_dir
awk '{ print } /^amd64\)/ { print "\t# asset=old-amd64.tar.xz"; print "asset=old.tar.xz" }' scripts/ffmpeg-dev.sh >x && mv x scripts/ffmpeg-dev.sh
run sh "$SCRIPTS/notes.sh" v2.0.1
printf '%s\n' "$NOTES" >"$T/want.out"
if [ "$CODE" = 0 ] && [ -z "$ERR" ] && cmp -s "$T/run.out" "$T/want.out"; then
	ok notes-asset-indented
else
	bad notes-asset-indented "
  code: $CODE
  stdout: [$OUT]
  stderr: [$ERR]"
fi

notes_dir
printf 'linux-amd64 linux\n' >scripts/release/platforms.txt
run sh "$SCRIPTS/notes.sh" v2.0.1
want notes-bad-platforms 1 '' 'release: scripts/release/platforms.txt is not a list of platforms'

notes_dir
run sh "$SCRIPTS/notes.sh" v2.0
want notes-bad-tag 1 '' "$F1"
run sh "$SCRIPTS/notes.sh"
want notes-usage 2 '' 'usage: sh scripts/release/notes.sh TAG'
run sh "$SCRIPTS/notes.sh" v2.0.1 x
want notes-usage-two 2 '' 'usage: sh scripts/release/notes.sh TAG'
run sh "$SCRIPTS/notes.sh" ''
want notes-usage-empty 2 '' 'usage: sh scripts/release/notes.sh TAG'

# ---------------------------------------------------------------- build.sh

# The stand-in for go. It logs each call as "CGO_ENABLED GOOS GOARCH GOARM
# GOAMD64 [arg]..." ("-" for an unset variable), with -o's value shortened
# to its last two parts, and for "go build ... -o FILE" writes FILE as a
# script that prints the main.version value and names its target. It
# prints a host path on stdout and on stderr, which build.sh must not show,
# and reads its stdin to the end.
# Its state is files in $FAKE_GO: "fail" or "skip" hold GOOS/GOARCH lines
# whose build fails, or succeeds and writes nothing; "print" holds what the
# script prints instead; "term" makes it send TERM to build.sh.
# For "go run ./cmd/osci notices OUT PROGRAM..." it writes OUT/go/LICENSE and
# OUT/MODULES, which names each program's target; "notices" holds the number
# of programs that it fails for, and "no-notices" makes it write nothing.
mkdir -p "$T/bin"
cat >"$T/bin/go" <<'EOF'
#!/bin/sh
set -eu
out=''
ver=''
prev=''
args=''
for a in "$@"; do
	shown=$a
	if [ "$prev" = -o ]; then
		out=$a
		if [ "$a" != /dev/null ]; then
			shown="$(basename -- "$(dirname -- "$a")")/$(basename -- "$a")"
		fi
	fi
	case $1:$a in
	run:/*) shown="$(basename -- "$(dirname -- "$a")")/$(basename -- "$a")" ;;
	esac
	case $a in
	*main.version=*) ver=${a##*main.version=} ;;
	esac
	args="$args [$shown]"
	prev=$a
done
printf '%s %s %s %s %s%s\n' "${CGO_ENABLED--}" "${GOOS--}" "${GOARCH--}" "${GOARM--}" "${GOAMD64--}" "$args" >>"$FAKE_GO/log"
echo "fake go: working in $FAKE_GO"
# go reads no stdin; this stand-in does, so a build.sh that let go inherit
# platforms.txt as its stdin would lose the list's later lines.
cat >/dev/null || :
if [ "$1 ${2-} ${3-}" = 'run ./cmd/osci notices' ]; then
	out=$4
	shift 4
	if [ -f "$FAKE_GO/notices" ] && [ "$(cat "$FAKE_GO/notices")" = "$#" ]; then
		echo "fake go: no licence in $FAKE_GO" >&2
		exit 1
	fi
	[ ! -f "$FAKE_GO/no-notices" ] || exit 0
	mkdir "$out" "$out/go"
	echo 'the Go licence' >"$out/go/LICENSE"
	for a in "$@"; do
		sed -n 2p "$a" >>"$out/MODULES"
	done
	exit 0
fi
[ "${1-}" = build ] || exit 97
if [ -f "$FAKE_GO/term" ]; then
	rm -f "$FAKE_GO/term"
	kill -TERM "$PPID"
fi
target="${GOOS-}/${GOARCH-}"
if [ -f "$FAKE_GO/fail" ] && grep -qxF "$target" "$FAKE_GO/fail"; then
	echo "fake go: build failed in $FAKE_GO" >&2
	exit 1
fi
if [ -f "$FAKE_GO/skip" ] && grep -qxF "$target" "$FAKE_GO/skip"; then
	exit 0
fi
if [ "$out" = /dev/null ]; then
	exit 0
fi
text=$ver
if [ -f "$FAKE_GO/print" ]; then
	text=$(cat "$FAKE_GO/print")
fi
printf "#!/bin/sh\n# built for %s%s\necho '%s'\n" "$target" "${GOARM:+ GOARM=$GOARM}" "$text" >"$out"
chmod 0755 "$out"
EOF
chmod 0755 "$T/bin/go"
# A go that must never run.
mkdir -p "$T/bin99"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\n: >"$FAKE_GO/ran99"\nexit 99\n' >"$T/bin99/go"
chmod 0755 "$T/bin99/go"
env_set FAKE_GO "$T/fakego"

# fake_ostx ARCH LINE: a stand-in ostranscoder that prints LINE only when it
# runs from the unpacked archive of linux-ARCH, from another directory, with
# LD_LIBRARY_PATH unset and its lib/ beside it. It also prints its own
# directory, a host path, on stderr, which build.sh must not show.
fake_ostx() {
	# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
	printf '#!/bin/sh\n# ostranscoder for %s\nd=$(dirname -- "$0")\ncase $d in */open-streamer-v*-linux-%s) ;; *) exit 1 ;; esac\n[ -z "${LD_LIBRARY_PATH+x}" ] || exit 1\n[ "$(pwd)" != "$(cd "$d" && pwd)" ] || exit 1\n[ -f "$d/lib/libx.so.1" ] || exit 1\necho "running in $d" >&2\necho %s\n' \
		"$1" "$1" "'$2'"
}

# bundle ARCH [LINE]: T/bundles.keep/ostranscoder-ARCH.tar, as CI's
# transcoder jobs tar it; its ostranscoder prints LINE (OSTX_LINE when LINE
# is absent; an empty LINE prints an empty line).
OSTX_LINE='ostranscoder wire 3 libavcodec 62.28.103'
bundle() {
	rm -rf "${T:?}/bsrc"
	b=$T/bsrc/ostranscoder-$1
	mkdir -p "$b/lib" "$b/LICENSE-ffmpeg" "$b/LICENSE-libraries/x264" "$T/bundles.keep"
	fake_ostx "$1" "${2-$OSTX_LINE}" >"$b/ostranscoder"
	chmod 0755 "$b/ostranscoder"
	echo "lib $1" >"$b/lib/libx.so.1"
	echo "copying $1" >"$b/LICENSE-ffmpeg/COPYING"
	echo "x264 $1" >"$b/LICENSE-libraries/x264/COPYING"
	echo "dejavu $1" >"$b/LICENSE-dejavu"
	tar -C "$T/bsrc" -cf "$T/bundles.keep/ostranscoder-$1.tar" "ostranscoder-$1"
}
bundle amd64
bundle arm64

# The fixture's platforms, in platforms.txt's order.
PLATFORMS='darwin-arm64 darwin arm64
linux-amd64 linux amd64
linux-arm64 linux arm64
linux-armv6 linux arm GOARM=6
windows-amd64 windows amd64'

# build_dir: T/w, a git checkout at fixture v2.0.1 whose one commit is at
# EPOCH, with LICENSE, the example config, the fixture platforms and
# ffmpeg-dev.sh; T/b holds both bundles; the stand-in's state, T/out and
# T/tmp are fresh; cwd = T/w.
build_dir() {
	cd "$T" || exit 1
	rm -rf "${T:?}/w" "${T:?}/out" "${T:?}/fakego" "${T:?}/b" "${T:?}/tmp"
	mkdir -p "$T/w/cmd/openstreamer" "$T/w/scripts/release" "$T/fakego" "$T/tmp"
	cp -R "$T/bundles.keep" "$T/b"
	cd "$T/w" || exit 1
	git init -q -b main .
	git config user.name test
	git config user.email test@example.invalid
	git config commit.gpgsign false
	fixture v2.0.1
	mkdir -p internal/console/site/assets internal/console/site/fonts/f internal/console/site/licenses/lib
	echo '<html>' >internal/console/site/index.html
	echo 'code' >internal/console/site/assets/LicensePage-a1.js
	echo 'OFL' >internal/console/site/fonts/f/OFL.txt
	echo 'lib' >internal/console/site/licenses/lib/LICENSE.txt
	echo 'npm' >internal/console/site/THIRD-PARTY-NOTICES.txt
	echo 'MIT License' >LICENSE
	echo 'version: 1' >cmd/openstreamer/openstreamer.example.yaml
	printf '%s\n' "$PLATFORMS" >scripts/release/platforms.txt
	cp "$T/n/scripts/ffmpeg-dev.sh" scripts/ffmpeg-dev.sh
	git add -A
	GIT_COMMITTER_DATE="@$EPOCH +0000" GIT_AUTHOR_DATE="@$EPOCH +0000" git commit -q -m first
}
notes_dir

# build ARGS...: runs build.sh ARGS with the stand-in first on PATH and
# TMPDIR in T/tmp.
build() {
	run env PATH="$T/bin:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" "$@"
}

# go_log: what the stand-in was called with, or nothing.
go_log() {
	if [ -f "$T/fakego/log" ]; then
		cat "$T/fakego/log"
	fi
}

# tmp_clean NAME: ok when build.sh and archives.sh left nothing in TMPDIR.
tmp_clean() {
	if [ -z "$(ls -A "$T/tmp")" ]; then
		ok "$1"
	else
		bad "$1" "[$(ls -A "$T/tmp")]"
	fi
}

host_note=''
if ! is_host_amd64; then
	host_note="release: not a linux/amd64 host: openstreamer's version and the archive's ostranscoder are not checked"
fi

# with_note TEXT: TEXT, after the host's note when there is one: what
# build.sh prints on stderr for a refusal after the version check.
with_note() {
	if [ -n "$host_note" ]; then
		printf '%s\n%s\n' "$host_note" "$1"
	else
		printf '%s\n' "$1"
	fi
}

want_assets=$(printf '%s\n' SHA256SUMS open-streamer-v2.0.1-darwin-arm64.tar.gz open-streamer-v2.0.1-linux-amd64.tar.gz \
	open-streamer-v2.0.1-linux-arm64.tar.gz open-streamer-v2.0.1-linux-armv6.tar.gz open-streamer-v2.0.1-windows-amd64.zip)
want_sums=$(printf '%s\n' "$want_assets" | grep -vx SHA256SUMS)
OKS='ok darwin-arm64
ok linux-amd64
ok linux-arm64
ok linux-armv6
ok windows-amd64'
V='[-trimpath] [-ldflags] [-s -w -X main.version=v2.0.1] [-o]'
want_go="0 darwin arm64 - - [build] $V [darwin-arm64/openstreamer] [./cmd/openstreamer]
0 linux amd64 - - [build] $V [linux-amd64/openstreamer] [./cmd/openstreamer]
0 linux arm64 - - [build] $V [linux-arm64/openstreamer] [./cmd/openstreamer]
0 linux arm 6 - [build] $V [linux-armv6/openstreamer] [./cmd/openstreamer]
0 windows amd64 - - [build] $V [windows-amd64/openstreamer.exe] [./cmd/openstreamer]
- - - - - [run] [./cmd/osci] [notices] [darwin-arm64/LICENSE-go] [darwin-arm64/openstreamer]
- - - - - [run] [./cmd/osci] [notices] [linux-amd64/LICENSE-go] [linux-amd64/openstreamer] [linux-amd64/ostranscoder]
- - - - - [run] [./cmd/osci] [notices] [linux-arm64/LICENSE-go] [linux-arm64/openstreamer] [linux-arm64/ostranscoder]
- - - - - [run] [./cmd/osci] [notices] [linux-armv6/LICENSE-go] [linux-armv6/openstreamer]
- - - - - [run] [./cmd/osci] [notices] [windows-amd64/LICENSE-go] [windows-amd64/openstreamer.exe]"

build_dir
build v2.0.1 "$T/out" "$T/b"
sums=$(cat "$T/out/dist/SHA256SUMS" 2>/dev/null) || sums=''
want build-ok 0 "$OKS$nl$sums" "$host_note"
got=$(cd "$T/out/dist" && LC_ALL=C ls -A) || got=""
check build-ok-list "$([ "$got" = "$want_assets" ] && echo 0 || echo 1)" "[$got]"
check build-ok-out "$([ "$(cd "$T/out" && LC_ALL=C ls -A)" = "dist${nl}notes" ] && echo 0 || echo 1)" "[$(ls -A "$T/out")]"
if (cd "$T/out/dist" && sha256sum -c SHA256SUMS >/dev/null) &&
	[ "$(cut -d ' ' -f 3- "$T/out/dist/SHA256SUMS")" = "$want_sums" ]; then
	ok build-ok-sums
else
	bad build-ok-sums "[$sums]"
fi
(cd "$T/w" && sh "$SCRIPTS/notes.sh" v2.0.1) >"$T/want.notes" 2>/dev/null || true
check build-ok-notes "$(cmp -s "$T/out/notes/NOTES.md" "$T/want.notes" && [ -s "$T/want.notes" ] && echo 0 || echo 1)" \
	"[$(cat "$T/out/notes/NOTES.md")]"
check build-ok-go "$([ "$(go_log)" = "$want_go" ] && echo 0 || echo 1)" "
  got:  [$(go_log)]
  want: [$want_go]"
case "$OUT$ERR" in
*"$T"* | *fake*) bad build-ok-no-path "[$OUT] [$ERR]" ;;
*) ok build-ok-no-path ;;
esac
tmp_clean build-ok-clean

# What each archive holds: the stand-in's openstreamer of its own target,
# the checkout's LICENSE and example config, and on Linux amd64 and arm64
# the bundle of that architecture, as CI built it.
x=$T/x
rm -rf "${x:?}"
mkdir -p "$x"
content=0
for p in darwin-arm64 linux-amd64 linux-arm64 linux-armv6; do
	tar -xzf "$T/out/dist/open-streamer-v2.0.1-$p.tar.gz" -C "$x" || content=1
done
(cd "$x" && unzip -q "$T/out/dist/open-streamer-v2.0.1-windows-amd64.zip") || content=1
want_tree='open-streamer-v2.0.1-darwin-arm64/LICENSE
open-streamer-v2.0.1-darwin-arm64/openstreamer
open-streamer-v2.0.1-darwin-arm64/openstreamer.example.yaml
open-streamer-v2.0.1-linux-amd64/LICENSE
open-streamer-v2.0.1-linux-amd64/LICENSE-dejavu
open-streamer-v2.0.1-linux-amd64/LICENSE-ffmpeg/COPYING
open-streamer-v2.0.1-linux-amd64/LICENSE-libraries/x264/COPYING
open-streamer-v2.0.1-linux-amd64/lib/libx.so.1
open-streamer-v2.0.1-linux-amd64/openstreamer
open-streamer-v2.0.1-linux-amd64/openstreamer.example.yaml
open-streamer-v2.0.1-linux-amd64/ostranscoder
open-streamer-v2.0.1-linux-arm64/LICENSE
open-streamer-v2.0.1-linux-arm64/LICENSE-dejavu
open-streamer-v2.0.1-linux-arm64/LICENSE-ffmpeg/COPYING
open-streamer-v2.0.1-linux-arm64/LICENSE-libraries/x264/COPYING
open-streamer-v2.0.1-linux-arm64/lib/libx.so.1
open-streamer-v2.0.1-linux-arm64/openstreamer
open-streamer-v2.0.1-linux-arm64/openstreamer.example.yaml
open-streamer-v2.0.1-linux-arm64/ostranscoder
open-streamer-v2.0.1-linux-armv6/LICENSE
open-streamer-v2.0.1-linux-armv6/openstreamer
open-streamer-v2.0.1-linux-armv6/openstreamer.example.yaml
open-streamer-v2.0.1-windows-amd64/LICENSE
open-streamer-v2.0.1-windows-amd64/openstreamer.example.yaml
open-streamer-v2.0.1-windows-amd64/openstreamer.exe'
# The licences of the Go code and of the console are in every archive.
for p in darwin-arm64 linux-amd64 linux-arm64 linux-armv6 windows-amd64; do
	for f in LICENSE-console/THIRD-PARTY-NOTICES.txt LICENSE-console/fonts/f/OFL.txt \
		LICENSE-console/licenses/lib/LICENSE.txt LICENSE-go/MODULES LICENSE-go/go/LICENSE; do
		want_tree="$want_tree${nl}open-streamer-v2.0.1-$p/$f"
	done
done
want_tree=$(printf '%s\n' "$want_tree" | LC_ALL=C sort)
[ "$(cd "$x" && find . -type f | sed 's|^[.]/||' | LC_ALL=C sort)" = "$want_tree" ] || content=1
for p in darwin-arm64:darwin/arm64 linux-amd64:linux/amd64 linux-arm64:linux/arm64 'linux-armv6:linux/arm GOARM=6'; do
	grep -qx "# built for ${p#*:}" "$x/open-streamer-v2.0.1-${p%%:*}/openstreamer" || content=1
done
grep -qx '# built for windows/amd64' "$x/open-streamer-v2.0.1-windows-amd64/openstreamer.exe" || content=1
for a in amd64 arm64; do
	d=$x/open-streamer-v2.0.1-linux-$a
	grep -qx "# ostranscoder for $a" "$d/ostranscoder" || content=1
	[ "$(cat "$d/lib/libx.so.1")" = "lib $a" ] || content=1
	[ "$(cat "$d/LICENSE-ffmpeg/COPYING")" = "copying $a" ] || content=1
	[ "$(cat "$d/LICENSE-libraries/x264/COPYING")" = "x264 $a" ] || content=1
	[ "$(cat "$d/LICENSE-dejavu")" = "dejavu $a" ] || content=1
done
for p in darwin-arm64:darwin/arm64 'linux-armv6:linux/arm GOARM=6' windows-amd64:windows/amd64; do
	[ "$(cat "$x/open-streamer-v2.0.1-${p%%:*}/LICENSE-go/MODULES")" = "# built for ${p#*:}" ] || content=1
done
for a in amd64 arm64; do
	[ "$(cat "$x/open-streamer-v2.0.1-linux-$a/LICENSE-go/MODULES")" = "# built for linux/$a$nl# ostranscoder for $a" ] || content=1
done
for d in "$x"/*/; do
	[ "$(cat "$d/LICENSE")" = 'MIT License' ] || content=1
	[ "$(cat "$d/LICENSE-console/licenses/lib/LICENSE.txt")" = lib ] || content=1
	[ "$(cat "$d/openstreamer.example.yaml")" = 'version: 1' ] || content=1
done
check build-ok-content "$content" "[$(cd "$x" && find . | LC_ALL=C sort)]"
# Every entry carries the commit's time.
dates=$(for p in darwin-arm64 linux-amd64 linux-arm64 linux-armv6; do
	TZ=UTC tar -tvzf "$T/out/dist/open-streamer-v2.0.1-$p.tar.gz" | awk '{ print $4, $5 }'
done | LC_ALL=C sort -u)
zdates=$(TZ=UTC unzip -Z -T "$T/out/dist/open-streamer-v2.0.1-windows-amd64.zip" | awk '$1 ~ /^-/ { print $7 }' | LC_ALL=C sort -u)
check build-ok-mtime "$([ "$dates" = '2025-12-08 00:00' ] && [ "$zdates" = 20251208.000000 ] && echo 0 || echo 1)" "[$dates] [$zdates]"

# The same input gives the same SHA256SUMS.
cp "$T/out/dist/SHA256SUMS" "$T/sums.first" 2>/dev/null || : >"$T/sums.first"
build_dir
build v2.0.1 "$T/out" "$T/b"
check build-deterministic "$([ "$CODE" = 0 ] && cmp -s "$T/sums.first" "$T/out/dist/SHA256SUMS" && echo 0 || echo 1)" "code $CODE [$ERR]"

# Relative OUT and BUNDLES, from the checkout.
build_dir
cp -R "$T/b" bundles
build v2.0.1 out bundles
check build-relative "$([ "$CODE" = 0 ] && cmp -s "$T/sums.first" "$T/w/out/dist/SHA256SUMS" &&
	[ -s "$T/w/out/notes/NOTES.md" ] && echo 0 || echo 1)" "code $CODE [$ERR]"

# Only platforms.txt's fourth field sets a variant: none comes from the
# caller's environment, and the caller's LD_LIBRARY_PATH does not reach the
# archive's ostranscoder.
build_dir
run env PATH="$T/bin:$PATH" TMPDIR="$T/tmp" GOARM=7 GOAMD64=v3 LD_LIBRARY_PATH="$T/nosuch" \
	sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
want build-env 0 - "$host_note"
check build-env-go "$([ "$(go_log)" = "$want_go" ] && echo 0 || echo 1)" "[$(go_log)]"

# A SHA256SUMS left in OUT/dist from an earlier run is not hashed into the
# new one.
build_dir
mkdir -p "$T/out/dist"
echo stale >"$T/out/dist/SHA256SUMS"
build v2.0.1 "$T/out" "$T/b"
check build-stale-sums "$([ "$CODE" = 0 ] && cmp -s "$T/sums.first" "$T/out/dist/SHA256SUMS" && echo 0 || echo 1)" "code $CODE [$ERR]"

# A file left in OUT/dist, hidden or not, is not an asset.
for stray in stray .stray; do
	build_dir
	mkdir -p "$T/out/dist"
	echo x >"$T/out/dist/$stray"
	build v2.0.1 "$T/out" "$T/b"
	case $ERR in
	"$LIST_ERR${nl}built:"*"  $stray${nl}"* | "$host_note$nl$LIST_ERR${nl}built:"*"  $stray${nl}"*)
		want "build-extra-asset-$stray" 1 - - ;;
	*) bad "build-extra-asset-$stray" "code $CODE [$ERR]" ;;
	esac
	tmp_clean "build-extra-asset-$stray-clean"
done
build_dir
mkdir -p "$T/out/dist/stray"
build v2.0.1 "$T/out" "$T/b"
want build-extra-dir 1 - "$(with_note 'release: SHA256SUMS cannot be written: OUT/dist holds something that is not a file')"

# An OUT that cannot be made, or an OUT/dist that cannot be entered: only
# the release: line, never mkdir's or cd's own message (they name the path).
build_dir
mkdir -p "$T/ro"
chmod 0500 "$T/ro"
if [ -w "$T/ro" ]; then
	ok 'build-out-unwritable (skipped: root writes to a 0500 directory)'
else
	build v2.0.1 "$T/ro/out" "$T/b"
	want build-out-unwritable 1 "$OKS" "$(with_note 'release: OUT/dist and OUT/notes cannot be made')"
	tmp_clean build-out-unwritable-clean
fi
chmod 0700 "$T/ro"
build_dir
mkdir -p "$T/out/dist"
chmod 000 "$T/out/dist"
if (cd "$T/out/dist") 2>/dev/null; then
	ok 'build-dist-unsearchable (skipped: root enters a 000 directory)'
else
	build v2.0.1 "$T/out" "$T/b"
	want build-dist-unsearchable 1 "$OKS" "$(with_note 'release: OUT/dist cannot be entered')"
	tmp_clean build-dist-unsearchable-clean
fi
chmod 0700 "$T/out/dist"

# refused NAME TEXT: the row NAME wants exit 1, every platform built, TEXT
# alone after the host's note, no host path, nothing left in TMPDIR, and
# OUT/dist still empty: OUT is judged before archives.sh runs.
refused() {
	want "$1" 1 "$OKS" "$(with_note "$2")"
	case "$OUT$ERR" in
	*"$T"*) bad "$1-no-path" "[$OUT] [$ERR]" ;;
	*) ok "$1-no-path" ;;
	esac
	tmp_clean "$1-clean"
	if [ -z "$(ls -A "$T/out/dist")" ]; then
		ok "$1-dist-empty"
	else
		bad "$1-dist-empty" "[$(ls -A "$T/out/dist")]"
	fi
}

# An OUT/dist or OUT/notes that exists but cannot be written: mkdir -p and
# cd succeed on it, so the refusal comes before archives.sh's or the notes'
# writes, whose messages name the path.
for d in dist notes; do
	build_dir
	mkdir -p "$T/out/dist" "$T/out/notes"
	chmod 0500 "$T/out/$d"
	if [ -w "$T/out/$d" ]; then
		chmod 0700 "$T/out/$d"
		ok "build-$d-unwritable (skipped: root writes to a 0500 directory)"
	else
		build v2.0.1 "$T/out" "$T/b"
		chmod 0700 "$T/out/$d"
		refused "build-$d-unwritable" 'release: OUT/dist and OUT/notes cannot be written'
	fi
done

# A NOTES.md that cannot be made in an OUT/notes that can be written:
# OUT/notes cannot be entered, or NOTES.md is read-only or a directory. The
# shell's message for the notes' redirection names the path.
build_dir
mkdir -p "$T/out/dist" "$T/out/notes"
chmod 0200 "$T/out/notes"
if (cd "$T/out/notes") 2>/dev/null; then
	chmod 0700 "$T/out/notes"
	ok 'build-notes-unenterable (skipped: root enters a 0200 directory)'
else
	build v2.0.1 "$T/out" "$T/b"
	chmod 0700 "$T/out/notes"
	refused build-notes-unenterable 'release: OUT/notes/NOTES.md cannot be written'
fi
build_dir
mkdir -p "$T/out/dist" "$T/out/notes"
echo old >"$T/out/notes/NOTES.md"
chmod 0444 "$T/out/notes/NOTES.md"
if [ -w "$T/out/notes/NOTES.md" ]; then
	ok 'build-notes-readonly (skipped: root writes to a 0444 file)'
else
	build v2.0.1 "$T/out" "$T/b"
	refused build-notes-readonly 'release: OUT/notes/NOTES.md cannot be written'
fi
build_dir
mkdir -p "$T/out/dist" "$T/out/notes/NOTES.md"
build v2.0.1 "$T/out" "$T/b"
refused build-notes-dir 'release: OUT/notes/NOTES.md cannot be written'

# An OUT/dist that can be written and entered but not read: its list
# cannot be taken.
build_dir
mkdir -p "$T/out/dist"
chmod 0300 "$T/out/dist"
if [ -r "$T/out/dist" ]; then
	chmod 0700 "$T/out/dist"
	ok 'build-dist-unreadable (skipped: root reads a 0300 directory)'
else
	build v2.0.1 "$T/out" "$T/b"
	chmod 0700 "$T/out/dist"
	refused build-dist-unreadable 'release: OUT/dist cannot be read'
fi

# A SHA256SUMS that is a directory: rm's own message names the path.
build_dir
mkdir -p "$T/out/dist/SHA256SUMS"
build v2.0.1 "$T/out" "$T/b"
want build-sums-dir 1 "$OKS" "$(with_note 'release: SHA256SUMS cannot be written: OUT/dist holds something that is not a file')"
tmp_clean build-sums-dir-clean

# An archive's name already in OUT/dist: a read-only file is replaced, a
# directory is refused. Neither rm's message nor the shell's for gzip's
# redirection is shown: they name the path.
build_dir
mkdir -p "$T/out/dist"
echo old >"$T/out/dist/open-streamer-v2.0.1-linux-amd64.tar.gz"
chmod 0444 "$T/out/dist/open-streamer-v2.0.1-linux-amd64.tar.gz"
build v2.0.1 "$T/out" "$T/b"
sums=$(cat "$T/out/dist/SHA256SUMS" 2>/dev/null) || sums=''
want build-archive-readonly 0 "$OKS$nl$sums" "$host_note"
tmp_clean build-archive-readonly-clean
for row in 'linux-amd64|tar.gz' 'windows-amd64|zip'; do
	build_dir
	mkdir -p "$T/out/dist/open-streamer-v2.0.1-${row%|*}.${row#*|}"
	build v2.0.1 "$T/out" "$T/b"
	want "build-archive-dir-${row#*|}" 1 "$OKS" "$(with_note "release: the archive of ${row%|*} cannot be written")"
	tmp_clean "build-archive-dir-${row#*|}-clean"
done

# A list with a platform the expected list does not hold: release_assets is
# the judge. A missing archive (archives.sh never writes one) is shown the
# same way; here a stray archive name.
build_dir
mkdir -p "$T/out/dist"
echo x >"$T/out/dist/open-streamer-v2.0.1-linux-amd64.zip"
build v2.0.1 "$T/out" "$T/b"
want build-extra-archive 1 - "$(with_note "$LIST_ERR
built:
  SHA256SUMS
  open-streamer-v2.0.1-darwin-arm64.tar.gz
  open-streamer-v2.0.1-linux-amd64.tar.gz
  open-streamer-v2.0.1-linux-amd64.zip
  open-streamer-v2.0.1-linux-arm64.tar.gz
  open-streamer-v2.0.1-linux-armv6.tar.gz
  open-streamer-v2.0.1-windows-amd64.zip
expected:
  SHA256SUMS
  open-streamer-v2.0.1-darwin-arm64.tar.gz
  open-streamer-v2.0.1-linux-amd64.tar.gz
  open-streamer-v2.0.1-linux-arm64.tar.gz
  open-streamer-v2.0.1-linux-armv6.tar.gz
  open-streamer-v2.0.1-windows-amd64.zip")"

# Every platform is tried before the refusal, which names each broken one
# and the command that shows go's own message (not shown: it can hold a
# host path).
build_dir
printf 'darwin/arm64\nlinux/arm\n' >"$T/fakego/fail"
build v2.0.1 "$T/out" "$T/b"
want build-go-fails 1 'ok linux-amd64
ok linux-arm64
ok windows-amd64' 'release: darwin-arm64 does not build: run CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./cmd/openstreamer
release: linux-armv6 does not build: run CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build ./cmd/openstreamer
release: these platforms do not build: darwin-arm64 linux-armv6'
check build-go-fails-all-tried "$([ "$(go_log | wc -l | tr -d ' ')" = 5 ] && echo 0 || echo 1)" "[$(go_log)]"
check build-go-fails-nothing-built "$([ -z "$(ls -A "$T/out/dist" 2>/dev/null)" ] && echo 0 || echo 1)" "[$(ls -A "$T/out/dist" 2>/dev/null)]"
tmp_clean build-go-fails-clean

# A program with a module that has no licence is not released. Go's own text
# is not shown. The two of a Linux archive are judged together.
for row in '1|darwin-arm64' '2|linux-amd64'; do
	build_dir
	echo "${row%|*}" >"$T/fakego/notices"
	build v2.0.1 "$T/out" "$T/b"
	want "build-no-go-licence-${row#*|}" 1 "$OKS" "$(with_note "release: the licences of the Go code in ${row#*|} cannot be collected: run go run ./cmd/osci notices OUT PROGRAM on its programs")"
	check "build-no-go-licence-${row#*|}-nothing-built" "$([ -z "$(ls -A "$T/out/dist" 2>/dev/null)" ] && echo 0 || echo 1)" "[$(ls -A "$T/out/dist" 2>/dev/null)]"
	tmp_clean "build-no-go-licence-${row#*|}-clean"
done
build_dir
: >"$T/fakego/no-notices"
build v2.0.1 "$T/out" "$T/b"
want build-go-licence-unwritten 1 "$OKS" "$(with_note 'release: the licences of the Go code in darwin-arm64 cannot be collected: run go run ./cmd/osci notices OUT PROGRAM on its programs')"
# A console that ships no notice has none to pass on.
build_dir
rm -r internal/console/site/fonts internal/console/site/licenses internal/console/site/THIRD-PARTY-NOTICES.txt
build v2.0.1 "$T/out" "$T/b"
want build-console-no-notice 0 - "$host_note"
check build-console-no-notice-tree "$(tar -tzf "$T/out/dist/$D.tar.gz" | grep -q LICENSE-console && echo 1 || echo 0)" "LICENSE-console is there"
# This repository's console ships its fonts' licences.
check console-site "$([ -s "$ROOT/internal/console/site/fonts/jetbrains-mono/OFL.txt" ] && echo 0 || echo 1)" "the site has no OFL.txt"

if is_host_amd64; then
	for row in 'dev|dev' 'space|v2.0.1 ' 'prefix|v2.0.1-dev+x' 'empty|'; do
		build_dir
		printf '%s\n' "${row#*|}" >"$T/fakego/print"
		build v2.0.1 "$T/out" "$T/b"
		want "build-wrong-version-${row%%|*}" 1 - 'release: openstreamer prints the wrong version'
	done
	tmp_clean build-wrong-version-clean
	# A binary that is not there does not print the version.
	build_dir
	echo linux/amd64 >"$T/fakego/skip"
	build v2.0.1 "$T/out" "$T/b"
	want build-version-missing 1 - 'release: openstreamer prints the wrong version'

	# The archive's ostranscoder: from the unpacked archive, elsewhere, with
	# LD_LIBRARY_PATH unset; one exact line.
	for row in 'old-avcodec|ostranscoder wire 3 libavcodec 61.3.100' 'no-wire|ostranscoder libavcodec 62.28.103' \
		'suffix|ostranscoder wire 3 libavcodec 62.28.103 x' 'empty|'; do
		bundle amd64 "${row#*|}"
		build_dir
		build v2.0.1 "$T/out" "$T/b"
		want "build-ostx-${row%%|*}" 1 - "release: the archive's ostranscoder does not run"
	done
	bundle amd64 "$OSTX_LINE${nl}ostranscoder wire 3 libavcodec 62.28.103"
	build_dir
	build v2.0.1 "$T/out" "$T/b"
	want build-ostx-two-lines 1 - "release: the archive's ostranscoder does not run"
	tmp_clean build-ostx-clean
	bundle amd64
else
	ok 'build-wrong-version (not a linux/amd64 host: skipped)'
	ok 'build-ostx (not a linux/amd64 host: skipped)'
fi

# A bundle must be there before anything is built: the plan's row, with an
# empty BUNDLES, then each bundle alone missing. A go that exits 99 is first
# on PATH; it must not run.
build_dir
mkdir -p "$T/empty"
run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/empty"
want build-no-bundle 1 '' 'release: a transcoder bundle is missing'
check build-no-bundle-no-go "$([ ! -e "$T/fakego/ran99" ] && [ ! -e "$T/out" ] && echo 0 || echo 1)" "go ran or OUT was made"
for arch in amd64 arm64; do
	build_dir
	rm -f "$T/b/ostranscoder-$arch.tar"
	run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
	want "build-no-bundle-$arch" 1 '' 'release: a transcoder bundle is missing'
	check "build-no-bundle-$arch-no-go" "$([ ! -e "$T/fakego/ran99" ] && [ ! -e "$T/out" ] && echo 0 || echo 1)" "go ran or OUT was made"
done
build_dir
run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/nosuch"
want build-no-bundle-dir 1 '' 'release: a transcoder bundle is missing'

# A bundle that is not ostranscoder-ARCH/ with its five entries.
for row in 'no-ostx|ostranscoder' 'no-lib|lib' 'no-licence|LICENSE-ffmpeg' 'no-libraries|LICENSE-libraries' 'no-dejavu|LICENSE-dejavu'; do
	build_dir
	rm -rf "${T:?}/bsrc"
	mkdir -p "$T/bsrc/ostranscoder-arm64/lib" "$T/bsrc/ostranscoder-arm64/LICENSE-ffmpeg" "$T/bsrc/ostranscoder-arm64/LICENSE-libraries"
	fake_ostx arm64 "$OSTX_LINE" >"$T/bsrc/ostranscoder-arm64/ostranscoder"
	echo x >"$T/bsrc/ostranscoder-arm64/LICENSE-dejavu"
	rm -rf "${T:?}/bsrc/ostranscoder-arm64/${row#*|}"
	tar -C "$T/bsrc" -cf "$T/b/ostranscoder-arm64.tar" ostranscoder-arm64
	run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
	want "build-bad-bundle-${row%%|*}" 1 '' 'release: ostranscoder-arm64.tar is not ostranscoder-arm64/ with ostranscoder, lib/, LICENSE-ffmpeg/, LICENSE-libraries/ and LICENSE-dejavu'
	check "build-bad-bundle-${row%%|*}-no-go" "$([ ! -e "$T/fakego/ran99" ] && [ ! -e "$T/out" ] && echo 0 || echo 1)" "go ran or OUT was made"
done
# The amd64 one too, which the release checks first.
build_dir
rm -rf "${T:?}/bsrc"
mkdir -p "$T/bsrc"
tar -C "$T/bsrc" -xf "$T/bundles.keep/ostranscoder-amd64.tar"
rm -rf "${T:?}/bsrc/ostranscoder-amd64/LICENSE-libraries"
tar -C "$T/bsrc" -cf "$T/b/ostranscoder-amd64.tar" ostranscoder-amd64
run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
want build-bad-bundle-no-libraries-amd64 1 '' 'release: ostranscoder-amd64.tar is not ostranscoder-amd64/ with ostranscoder, lib/, LICENSE-ffmpeg/, LICENSE-libraries/ and LICENSE-dejavu'
# The amd64 tarball holding the arm64 bundle.
build_dir
cp "$T/bundles.keep/ostranscoder-arm64.tar" "$T/b/ostranscoder-amd64.tar"
run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
want build-bad-bundle-swapped 1 '' 'release: ostranscoder-amd64.tar is not ostranscoder-amd64/ with ostranscoder, lib/, LICENSE-ffmpeg/, LICENSE-libraries/ and LICENSE-dejavu'
build_dir
echo 'not a tar' >"$T/b/ostranscoder-amd64.tar"
run env PATH="$T/bin99:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
want build-bad-bundle-not-tar 1 '' 'release: ostranscoder-amd64.tar is not ostranscoder-amd64/ with ostranscoder, lib/, LICENSE-ffmpeg/, LICENSE-libraries/ and LICENSE-dejavu'
check build-bad-bundle-no-go "$([ ! -e "$T/fakego/ran99" ] && echo 0 || echo 1)" "go ran"
tmp_clean build-bad-bundle-clean

build_dir
build v2.0 "$T/out" "$T/b"
want build-bad-tag 1 '' "$F1"
check build-bad-tag-nothing-written "$([ ! -e "$T/out" ] && [ -z "$(go_log)" ] && echo 0 || echo 1)" "OUT was made or go ran"
for row in 'rc|v2.0.1-rc.1' 'no-v|2.0.1' 'compile-only|--compile-only'; do
	build_dir
	build "${row#*|}" "$T/out" "$T/b"
	want "build-bad-tag-${row%%|*}" 1 '' "$F1"
done

USAGE='usage: sh scripts/release/build.sh TAG OUT BUNDLES
       sh scripts/release/build.sh --compile-only'
build_dir
build v2.0.1 "$T/out"
want build-usage 2 '' "$USAGE"
build ''
want build-usage-one-empty 2 '' "$USAGE"
build
want build-usage-none 2 '' "$USAGE"
build --compile-only x
want build-usage-compile-only-arg 2 '' "$USAGE"
build v2.0.1 '' "$T/b"
want build-usage-empty-out 2 '' "$USAGE"
build v2.0.1 "$T/out" ''
want build-usage-empty-bundles 2 '' "$USAGE"
build '' "$T/out" "$T/b"
want build-usage-empty-tag 2 '' "$USAGE"

# The list is refused before anything is built.
build_dir
printf 'linux-amd64 linux\n' >scripts/release/platforms.txt
build v2.0.1 "$T/out" "$T/b"
want build-bad-platforms 1 '' 'release: scripts/release/platforms.txt is not a list of platforms'
check build-bad-platforms-no-go "$([ -z "$(go_log)" ] && echo 0 || echo 1)" "[$(go_log)]"
for p in linux-amd64 linux-arm64; do
	build_dir
	grep -v "^$p " scripts/release/platforms.txt >x && mv x scripts/release/platforms.txt
	build v2.0.1 "$T/out" "$T/b"
	want "build-no-$p" 1 '' 'release: scripts/release/platforms.txt has no linux-amd64 or no linux-arm64'
done
for f in LICENSE cmd/openstreamer/openstreamer.example.yaml; do
	build_dir
	rm "$f"
	build v2.0.1 "$T/out" "$T/b"
	want "build-no-$(basename -- "$f")" 1 '' 'release: LICENSE or cmd/openstreamer/openstreamer.example.yaml is missing'
	check "build-no-$(basename -- "$f")-no-go" "$([ -z "$(go_log)" ] && echo 0 || echo 1)" "[$(go_log)]"
done

# The archives' time is the commit's: without a commit there is none.
build_dir
rm -rf .git
run env PATH="$T/bin:$PATH" TMPDIR="$T/tmp" GIT_CEILING_DIRECTORIES="$T" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
want build-no-commit 1 '' "release: the commit's time cannot be read"

# notes.sh refuses after the archives: its message is the build's.
build_dir
printf 'version dev\n' >internal/console/console.lock
build v2.0.1 "$T/out" "$T/b"
want build-notes-fail 1 - "$(with_note 'release: console.lock does not pin a release')"
tmp_clean build-notes-fail-clean

# A work directory that cannot be made.
build_dir
run env PATH="$T/bin:$PATH" TMPDIR="$T/nosuch" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
want build-no-tmp 1 '' 'release: a work directory cannot be made'

# A cancelled build leaves nothing in TMPDIR.
build_dir
: >"$T/fakego/term"
build v2.0.1 "$T/out" "$T/b"
check build-cancelled "$([ "$CODE" = 1 ] && echo 0 || echo 1)" "code $CODE [$OUT] [$ERR]"
tmp_clean build-cancelled-clean

# Under a locale that collates, ls and the glob would not sort bytewise.
# Only where such a locale is installed.
loc=$(locale -a 2>/dev/null | grep -ix -e 'en_US[.]utf-\{0,1\}8' | head -n 1) || loc=''
if [ -n "$loc" ]; then
	build_dir
	run env LC_ALL="$loc" PATH="$T/bin:$PATH" TMPDIR="$T/tmp" sh "$SCRIPTS/build.sh" v2.0.1 "$T/out" "$T/b"
	want build-locale 0 - "$host_note"
	check build-locale-sums "$(cmp -s "$T/sums.first" "$T/out/dist/SHA256SUMS" && echo 0 || echo 1)" "[$(cat "$T/out/dist/SHA256SUMS")]"
else
	ok 'build-locale (no en_US.UTF-8 locale: skipped)'
fi

# ---------------------------------------------------------------- --compile-only

build_dir
build --compile-only
want compile-ok 0 "$OKS" ''
want_compile="0 darwin arm64 - - [build] [-o] [/dev/null] [./cmd/openstreamer]
0 linux amd64 - - [build] [-o] [/dev/null] [./cmd/openstreamer]
0 linux arm64 - - [build] [-o] [/dev/null] [./cmd/openstreamer]
0 linux arm 6 - [build] [-o] [/dev/null] [./cmd/openstreamer]
0 windows amd64 - - [build] [-o] [/dev/null] [./cmd/openstreamer]"
check compile-ok-go "$([ "$(go_log)" = "$want_compile" ] && echo 0 || echo 1)" "
  got:  [$(go_log)]
  want: [$want_compile]"
check compile-ok-writes-nothing "$([ "$(LC_ALL=C ls -A)" = "$(printf '.git\nLICENSE\nVERSION\ncmd\ndocs\ninternal\nscripts')" ] && echo 0 || echo 1)" "[$(ls -A)]"

build_dir
run env PATH="$T/bin:$PATH" TMPDIR="$T/tmp" GOARM=7 GOAMD64=v3 sh "$SCRIPTS/build.sh" --compile-only
want compile-env 0 "$OKS" ''
check compile-env-go "$([ "$(go_log)" = "$want_compile" ] && echo 0 || echo 1)" "[$(go_log)]"

build_dir
printf 'linux/amd64\nwindows/amd64\n' >"$T/fakego/fail"
build --compile-only
want compile-fails 1 'ok darwin-arm64
ok linux-arm64
ok linux-armv6' 'release: linux-amd64 does not build: run CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/openstreamer
release: windows-amd64 does not build: run CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./cmd/openstreamer
release: these platforms do not build: linux-amd64 windows-amd64'
check compile-fails-all-tried "$([ "$(go_log | wc -l | tr -d ' ')" = 5 ] && echo 0 || echo 1)" "[$(go_log)]"

# The last line without its newline is still a platform.
build_dir
printf '%s' "$PLATFORMS" >scripts/release/platforms.txt
build --compile-only
want compile-no-final-newline 0 "$OKS" ''

build_dir
printf 'linux-amd64 linux amd64 GOAMD64\n' >scripts/release/platforms.txt
build --compile-only
want compile-bad-platforms 1 '' 'release: scripts/release/platforms.txt is not a list of platforms'

# This repository's list: one ok per line.
build_dir
cp "$SCRIPTS/platforms.txt" scripts/release/platforms.txt
build --compile-only
want compile-real-list 0 "$(awk '{ print "ok " $1 }' "$SCRIPTS/platforms.txt")" ''

finish
