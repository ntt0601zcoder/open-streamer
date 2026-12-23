#!/bin/sh
# The release run's build job (R-RL4, R-RL7, R-RL8), and on every pull
# request the compile of every release platform (CI's vet job, with
# --compile-only). Run from the repository root. It publishes nothing.
#
# usage: sh scripts/release/build.sh TAG OUT BUNDLES
#        sh scripts/release/build.sh --compile-only
#
# --compile-only: compiles ./cmd/openstreamer for every line of
#   scripts/release/platforms.txt with CGO_ENABLED=0 into /dev/null, prints
#   "ok <name>" per platform, and after trying all of them refuses with
#   "these platforms do not build: <names>". It writes nothing.
#
# TAG OUT BUNDLES: the release build.
#   TAG      vMAJOR.MINOR.PATCH, stamped into openstreamer (main.version)
#   OUT      written: OUT/dist/ (the files of release_assets TAG) and
#            OUT/notes/NOTES.md (notes.sh)
#   BUNDLES  the directory holding ostranscoder-amd64.tar and
#            ostranscoder-arm64.tar, as CI's transcoder jobs tar them: one
#            directory ostranscoder-<arch>/ with ostranscoder, lib/,
#            LICENSE-ffmpeg/, LICENSE-libraries/ and LICENSE-dejavu
#   For each platform it builds openstreamer (openstreamer.exe on windows)
#   with -trimpath and -ldflags "-s -w -X main.version=TAG" into a stage,
#   beside LICENSE and cmd/openstreamer/openstreamer.example.yaml; on
#   linux-amd64 and linux-arm64 the bundle of that architecture's five
#   entries too. Every stage gets LICENSE-go/, the licences of the Go
#   modules linked into its programs and of Go itself (cmd/osci notices,
#   from the module cache and the toolchain): a module without one is
#   refused. LICENSE-console/ holds the notices that the embedded console
#   ships in internal/console/site/: the files below licenses/, and those
#   named as a licence or a notice, but no file of assets/. archives.sh
#   packs the stage with SOURCE_DATE_EPOCH = the commit's time. Then
#   SHA256SUMS, the list check against release_assets TAG, and the notes.
#   On a linux/amd64 host it checks that the stage's linux-amd64
#   openstreamer -version prints exactly TAG, and that the ostranscoder of
#   the unpacked linux-amd64 archive, run from another directory with
#   LD_LIBRARY_PATH unset, prints one line "ostranscoder wire N libavcodec
#   62.x.y". Elsewhere it says that these are not checked.
#
# needs:  Go; git; GNU tar; gzip; zip; sha256sum
# env:    a variant of an architecture (GOARM, GOAMD64, ...) comes only
#         from platforms.txt's fourth field: the caller's is ignored
# stdout: "ok <name>" per platform; then, in a release build, SHA256SUMS
# stderr: "release: ..." on a refusal; for a platform that does not build,
#         one line with the command that shows go's message; after the
#         list check's refusal, the built list and the expected one.
#         Neither go's own text nor a program's stderr is shown: it can
#         hold a host path.
# exit:   1 refused; 2 usage
set -eu
LC_ALL=C
export LC_ALL

usage='usage: sh scripts/release/build.sh TAG OUT BUNDLES
       sh scripts/release/build.sh --compile-only'
if [ "$#" -eq 1 ] && [ "$1" = --compile-only ]; then
	mode=compile
elif [ "$#" -eq 3 ] && [ -n "$1" ] && [ -n "$2" ] && [ -n "$3" ]; then
	mode=build
else
	echo "$usage" >&2
	exit 2
fi

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$here/lib.sh"
. "$here/repo.sh"

unset GO386 GOAMD64 GOARM GOARM64 GOMIPS GOMIPS64 GOPPC64 GORISCV64 GOWASM

list=scripts/release/platforms.txt
nl='
'

if [ "$mode" = build ]; then
	tag=$1
	out=$2
	bundles=$3
	is_final "$tag" || fail 'the version is not vMAJOR.MINOR.PATCH'
	release_assets "$tag" >/dev/null
	# The two platforms that carry the transcoder.
	awk '$1 == "linux-amd64" { a = 1 } $1 == "linux-arm64" { b = 1 } END { exit !(a && b) }' "$list" ||
		fail 'scripts/release/platforms.txt has no linux-amd64 or no linux-arm64'
	if [ ! -f LICENSE ] || [ ! -f cmd/openstreamer/openstreamer.example.yaml ]; then
		fail 'LICENSE or cmd/openstreamer/openstreamer.example.yaml is missing'
	fi
	if [ ! -f "$bundles/ostranscoder-amd64.tar" ] || [ ! -f "$bundles/ostranscoder-arm64.tar" ]; then
		fail 'a transcoder bundle is missing'
	fi
	bundles=$(CDPATH='' cd -- "$bundles" && pwd)
	epoch=$(git log -1 --format=%ct 2>/dev/null) || epoch=''
	case $epoch in
	'' | *[!0-9]*) fail "the commit's time cannot be read" ;;
	esac
else
	# The list's form, judged as a release judges it; the version is a
	# placeholder.
	release_assets v0.0.0 >/dev/null
fi

work=$(mktemp -d 2>/dev/null) || fail 'a work directory cannot be made'
trap 'rm -rf -- "${work:?}"' EXIT
trap 'exit 1' HUP INT TERM
work=$(CDPATH='' cd -- "$work" && pwd)

if [ "$mode" = build ]; then
	# Each bundle is unpacked here; only its five entries are used.
	for arch in amd64 arm64; do
		b=$work/bundles/$arch
		mkdir -p -- "$b"
		d=$b/ostranscoder-$arch
		if ! tar -C "$b" -xf "$bundles/ostranscoder-$arch.tar" >/dev/null 2>&1 ||
			[ ! -f "$d/ostranscoder" ] || [ ! -d "$d/lib" ] ||
			[ ! -d "$d/LICENSE-ffmpeg" ] || [ ! -d "$d/LICENSE-libraries" ] ||
			[ ! -f "$d/LICENSE-dejavu" ]; then
			fail "ostranscoder-$arch.tar is not ostranscoder-$arch/ with ostranscoder, lib/, LICENSE-ffmpeg/, LICENSE-libraries/ and LICENSE-dejavu"
		fi
	done
	stage=$work/stage
	mkdir -p -- "$stage"
fi

# Every platform is tried, so that one run names each that is broken. go's
# own text is not shown: the refusal names the command that shows it. go
# reads no stdin, so it cannot take the list's lines.
failed=''
while IFS=' ' read -r name os arch var || [ -n "${name-}" ]; do
	if [ "$mode" = compile ]; then
		set -- build -o /dev/null ./cmd/openstreamer
	else
		exe=''
		if [ "$os" = windows ]; then
			exe=.exe
		fi
		mkdir -p -- "$stage/$name"
		set -- build -trimpath -ldflags "-s -w -X main.version=$tag" \
			-o "$stage/$name/openstreamer$exe" ./cmd/openstreamer
	fi
	if env CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" ${var:+"$var"} go "$@" </dev/null >/dev/null 2>&1; then
		echo "ok $name"
	else
		note "$name does not build: run CGO_ENABLED=0 GOOS=$os GOARCH=$arch${var:+ $var} go build ./cmd/openstreamer"
		failed="$failed $name"
	fi
done <"$list"
[ -z "$failed" ] || fail "these platforms do not build:$failed"

if [ "$mode" = compile ]; then
	exit 0
fi

amd64_host=0
if [ "$(uname -s)-$(uname -m)" = Linux-x86_64 ]; then
	amd64_host=1
	got=$("$stage/linux-amd64/openstreamer" -version 2>/dev/null </dev/null) || got=''
	[ "$got" = "$tag" ] || fail 'openstreamer prints the wrong version'
else
	note "not a linux/amd64 host: openstreamer's version and the archive's ostranscoder are not checked"
fi

# The console's own notices, by their paths in its site.
site=internal/console/site
(cd "$site" 2>/dev/null && find . -path ./assets -prune -o -type f \( -path './licenses/*' -o \
	-iname 'LICEN[CS]E*' -o -iname 'COPYING*' -o -iname 'NOTICE*' -o -iname 'THIRD-PARTY*' -o -iname 'OFL*' \) -print) |
	sed 's|^[.]/||' >"$work/console.list"
while IFS=' ' read -r name os arch var || [ -n "${name-}" ]; do
	cp -- LICENSE "$stage/$name/LICENSE"
	cp -- cmd/openstreamer/openstreamer.example.yaml "$stage/$name/openstreamer.example.yaml"
	set -- "$stage/$name/openstreamer"
	if [ "$os" = windows ]; then
		set -- "$stage/$name/openstreamer.exe"
	fi
	case $name in
	linux-amd64 | linux-arm64)
		d=$work/bundles/${name#linux-}/ostranscoder-${name#linux-}
		cp -R -- "$d/ostranscoder" "$d/lib" "$d/LICENSE-ffmpeg" "$d/LICENSE-libraries" "$d/LICENSE-dejavu" \
			"$stage/$name/"
		set -- "$@" "$stage/$name/ostranscoder"
		;;
	esac
	# go run is for this host, whatever target the caller's environment has.
	if ! env -u GOOS -u GOARCH go run ./cmd/osci notices "$stage/$name/LICENSE-go" "$@" </dev/null >/dev/null 2>&1 ||
		[ ! -s "$stage/$name/LICENSE-go/go/LICENSE" ]; then
		fail "the licences of the Go code in $name cannot be collected: run go run ./cmd/osci notices OUT PROGRAM on its programs"
	fi
	while IFS= read -r f; do
		mkdir -p -- "$stage/$name/LICENSE-console/$(dirname -- "$f")"
		cp -- "$site/$f" "$stage/$name/LICENSE-console/$f"
	done <"$work/console.list"
done <"$list"

# Neither mkdir's nor cd's own message is shown: they name the path.
mkdir -p -- "$out/dist" "$out/notes" 2>/dev/null ||
	fail 'OUT/dist and OUT/notes cannot be made'
dist=$(CDPATH='' cd -- "$out/dist" 2>/dev/null && pwd) ||
	fail 'OUT/dist cannot be entered'
# mkdir -p and cd succeed on a directory that exists but cannot be written;
# the later writes' messages (archives.sh's, the notes' redirection) name it.
[ -w "$out/dist" ] && [ -w "$out/notes" ] || fail 'OUT/dist and OUT/notes cannot be written'
# The shell's message for a NOTES.md that cannot be made names the path
# (OUT/notes cannot be entered; NOTES.md is read-only or a directory), so
# it is made here with that message dropped. true, not ":": dash exits
# with status 2 on a failed redirection of a special built-in.
true 2>/dev/null >"$out/notes/NOTES.md" || fail 'OUT/notes/NOTES.md cannot be written'
# A dist that can be written but not read would be refused later as one
# that holds something that is not a file.
[ -r "$out/dist" ] || fail 'OUT/dist cannot be read'
SOURCE_DATE_EPOCH=$epoch sh "$here/archives.sh" "$tag" "$stage" "$dist" || exit 1

if [ "$amd64_host" = 1 ]; then
	mkdir -p -- "$work/unpack"
	tar -C "$work/unpack" -xzf "$dist/open-streamer-$tag-linux-amd64.tar.gz" >/dev/null 2>&1 ||
		fail "the archive's ostranscoder does not run"
	ostx=$work/unpack/open-streamer-$tag-linux-amd64/ostranscoder
	got=$(
		unset LD_LIBRARY_PATH
		cd / && "$ostx" -version 2>/dev/null </dev/null
	) || got=''
	case $got in
	*"$nl"*) fail "the archive's ostranscoder does not run" ;;
	esac
	printf '%s\n' "$got" | grep -Eqx 'ostranscoder wire [0-9]+ libavcodec 62\.[0-9]+\.[0-9]+' ||
		fail "the archive's ostranscoder does not run"
fi

# A SHA256SUMS of an earlier run would be hashed into the new one.
rm -f -- "${dist:?}/SHA256SUMS" 2>/dev/null ||
	fail 'SHA256SUMS cannot be written: OUT/dist holds something that is not a file'
(cd "$dist" && sha256sum -- * >SHA256SUMS) 2>/dev/null ||
	fail 'SHA256SUMS cannot be written: OUT/dist holds something that is not a file'

built=$(cd "$dist" && ls -A)
expected=$(release_assets "$tag")
if [ "$built" != "$expected" ]; then
	note 'the built assets are not the expected list'
	{
		echo 'built:'
		printf '%s\n' "$built" | sed 's/^/  /'
		echo 'expected:'
		printf '%s\n' "$expected" | sed 's/^/  /'
	} >&2
	exit 1
fi

sh "$here/notes.sh" "$tag" >"$out/notes/NOTES.md" || exit 1
cat "$dist/SHA256SUMS"
