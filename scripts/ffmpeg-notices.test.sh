#!/bin/sh
# Tests scripts/ffmpeg-notices.sh on the sample lists and notices of
# scripts/testdata/ffmpeg-notices/, on fake libraries and on a fake recipe
# folder; and, on the same lists, the check that the bundle has the encoders
# they name (scripts/ostranscoder-probes.sh, scripts/bundle-ostranscoder.sh).
# No row uses the network, the real archive or the real lists.
#
# usage: sh scripts/ffmpeg-notices.test.sh
set -eu

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd) || exit 1
T=$(mktemp -d) || exit 1
if [ -z "$T" ] || [ ! -d "$T" ]; then
	exit 1
fi
trap 'cd / && rm -rf "${T:?}"' EXIT
trap 'exit 1' HUP INT TERM
failures=0

ok() { echo "ok   $*"; }
bad() {
	echo "FAIL $*" >&2
	failures=$((failures + 1))
}

A64=$(printf '%064d' 0 | tr 0 a)
B64=$(printf '%064d' 0 | tr 0 b)
FLAGS='--enable-gpl --enable-version3 --disable-debug --enable-shared --disable-static --enable-pic --enable-cuda-llvm --enable-libalpha --enable-libgamma-a --enable-libgamma-b --disable-libfdk-aac'

# derived TARGET SHA RECIPE ENTRY...: the digest of a list's "# derived" line,
# made here without the script: the archive's name, its sha256, the recipe's
# commit and the entries, "<name> <flag|-> <source> <commit>" each, sorted.
derived() {
	{
		printf 'asset ffmpeg-n0.0.0-%s-gpl-shared-8.1.tar.xz\nsha256 %s\nrecipe %s\n' "$1" "$2" "$3"
		shift 3
		printf '%s\n' "$@"
	} | sha256sum | cut -d ' ' -f 1
}

# lib TARGET FLAGS: C/prefix/TARGET/lib with libavutil.so.60 and
# libavutil.so.60.8.100, each: binary bytes, a NUL, the configure line, a
# NUL, and binary data that holds a flag, larger than a pipe's buffer.
lib() {
	mkdir -p "$C/prefix/$1/lib"
	for f in libavutil.so.60 libavutil.so.60.8.100; do
		{
			printf 'ELF\001\377\200 --enable-libbefore\0'
			printf '%s\0' "--prefix=/ffbuild/prefix --arch=x $2 --extra-libs='-lgomp -ldl'"
			printf '\002\376 --enable-libbogus \0'
			head -c 300000 /dev/zero
			printf ' --enable-libbogus'
		} >"$C/prefix/$1/lib/$f"
	done
}

# case_dir NAME: C, a fresh folder with scripts/ (the script and a pin), the
# sample notices, and a library per target. The script finds the pin beside
# itself.
case_dir() {
	C=$T/$1
	mkdir -p "$C/scripts"
	cp "$here/ffmpeg-notices.sh" "$C/scripts/"
	cat >"$C/scripts/ffmpeg-dev.sh" <<PIN
release=autobuild-X
case \$1 in
amd64)
	asset=ffmpeg-n0.0.0-linux64-gpl-shared-8.1.tar.xz
	sum=$A64
	;;
arm64)
	asset=ffmpeg-n0.0.0-linuxarm64-gpl-shared-8.1.tar.xz
	sum=$B64
	;;
esac
PIN
	cp -R "$here/testdata/ffmpeg-notices" "$C/notices"
	lib linux64 "$FLAGS"
	lib linuxarm64 "$FLAGS"
}

# run ARGS...: runs ffmpeg-notices.sh ARGS; sets CODE, OUT and ERR.
run() {
	if bash "$C/scripts/ffmpeg-notices.sh" "$@" >"$T/run.out" 2>"$T/run.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/run.out")
	ERR=$(cat "$T/run.err")
}

# want NAME CODE OUT ERR: ok when all three are the last run's ("-" leaves
# one unchecked) and nothing it printed holds the temporary folder's path.
want() {
	case "$OUT$ERR" in
	*"$T"*)
		bad "$1" "a message holds a host path: [$OUT] [$ERR]"
		return
		;;
	esac
	if [ "$CODE" = "$2" ] && { [ "$3" = - ] || [ "$OUT" = "$3" ]; } && { [ "$4" = - ] || [ "$ERR" = "$4" ]; }; then
		ok "$1"
	else
		bad "$1" "
  code: $CODE (want $2)
  stdout: [$OUT]
  want:   [$3]
  stderr: [$ERR]
  want:   [$4]"
	fi
}

check() { run check amd64 "$C/prefix/linux64" "$C/notices"; }

# edit FILE SED-SCRIPT: edits a file of the case.
edit() {
	sed "$2" "$C/$1" >"$C/edit.tmp"
	mv "$C/edit.tmp" "$C/$1"
}

# ---------------------------------------------------------------- check

# Both library files are there, the build switches need no entry, and the
# flags before and after the configure line's NULs are not read.
case_dir sample
check
want sample 0 '' ''
# beta's folder is on linux64.list alone: arm64's check knows it.
run check arm64 "$C/prefix/linuxarm64" "$C/notices"
want sample-arm64 0 '' ''
(cd "$C" && bash scripts/ffmpeg-notices.sh check amd64 prefix/linux64 notices) >/dev/null 2>&1 &&
	ok sample-relative || bad sample-relative

case_dir unknown-flag
lib linux64 "$FLAGS --enable-libfoo"
check
want unknown-flag 1 '' 'ffmpeg-notices: --enable-libfoo of the linux64 archive has no entry in linux64.list'

# Every problem is reported, not the first alone.
case_dir several
lib linux64 "$FLAGS --enable-libfoo --enable-libbar"
rm -r "$C/notices/alpha"
check
want several 1 '' 'ffmpeg-notices: --enable-libfoo of the linux64 archive has no entry in linux64.list
ffmpeg-notices: --enable-libbar of the linux64 archive has no entry in linux64.list
ffmpeg-notices: alpha of linux64.list has no notice folder'

case_dir no-folder
rm -r "$C/notices/beta"
check
want no-folder 1 '' 'ffmpeg-notices: beta of linux64.list has no notice folder'
case_dir no-source
rm "$C/notices/beta/SOURCE"
check
want no-source 1 '' 'ffmpeg-notices: the notice of beta has no SOURCE'
case_dir source-only
rm "$C/notices/beta/COPYING"
check
want source-only 1 '' 'ffmpeg-notices: the notice of beta has no licence file'
case_dir empty-licence
printf ' \n\n' >"$C/notices/beta/COPYING"
check
want empty-licence 1 '' 'ffmpeg-notices: COPYING of beta is empty'
# A NOTICE, PATENTS or AUTHORS goes with a licence; it is none.
case_dir patents-only
mv "$C/notices/beta/COPYING" "$C/notices/beta/PATENTS"
check
want patents-only 1 '' 'ffmpeg-notices: the notice of beta has no licence file'
# The names upstreams use, whatever the case.
for n in LICENSE.txt License COPYING.LESSER Copyright LICENCE UNLICENSE; do
	case_dir "name-$n"
	mv "$C/notices/beta/COPYING" "$C/notices/beta/$n"
	check
	want "name-$n" 0 '' ''
done
# What the release's archives.sh would refuse much later.
case_dir symlink
ln -s COPYING "$C/notices/beta/LICENSE"
check
want symlink 1 '' 'ffmpeg-notices: the notice of beta holds something that is not a plain file named with [A-Za-z0-9._+-]'
case_dir odd-name
cp "$C/notices/beta/COPYING" "$C/notices/beta/COPYING (1)"
check
want odd-name 1 '' 'ffmpeg-notices: the notice of beta holds something that is not a plain file named with [A-Za-z0-9._+-]'
# A list derived again, with the notice of the old source.
case_dir old-notice
edit notices/beta/SOURCE 's/^commit .*/commit v1.0.0/'
check
want old-notice 1 '' 'ffmpeg-notices: the notice of beta is of v1.0.0, and linux64.list has v2.0.0'
case_dir no-commit
edit notices/beta/SOURCE '/^commit /d'
check
want no-commit 1 '' 'ffmpeg-notices: SOURCE of beta names no commit'

case_dir component-missing
edit notices/gamma/THIRD-PARTY '/^=== third_party/,/licence of delta/d'
check
want component-missing 1 '' 'ffmpeg-notices: THIRD-PARTY of gamma lacks third_party/delta'
case_dir component-crate-missing
edit notices/gamma/THIRD-PARTY '/^=== crate:/d'
check
want component-crate-missing 1 '' 'ffmpeg-notices: THIRD-PARTY of gamma lacks crate:epsilon@1.2.3'
case_dir component-no-text
edit notices/gamma/THIRD-PARTY '/licence of delta/d'
check
want component-no-text 1 '' 'ffmpeg-notices: THIRD-PARTY of gamma lacks third_party/delta'
# The text under a header that SOURCE does not list (a component dropped
# from it) is not the text of the component before.
case_dir component-stale-next
edit notices/gamma/THIRD-PARTY 's/.*licence of delta.*/=== crate:old@1.0.0 crates.io MIT\nThe text of old./'
check
want component-stale-next 1 '' 'ffmpeg-notices: THIRD-PARTY of gamma lacks third_party/delta'
# A line of a licence that only starts as a header does is its text.
case_dir component-odd-text
edit notices/gamma/THIRD-PARTY 's/.*licence of delta.*/=== LICENCE ===/'
check
want component-odd-text 0 '' ''
case_dir no-third-party
rm "$C/notices/gamma/THIRD-PARTY"
check
want no-third-party 1 '' 'ffmpeg-notices: THIRD-PARTY of gamma lacks third_party/delta
ffmpeg-notices: THIRD-PARTY of gamma lacks crate:epsilon@1.2.3'
# The search for components must have been made: SOURCE says "none".
case_dir components-unsaid
edit notices/alpha/SOURCE '/^components: none$/d'
check
want components-unsaid 1 '' 'ffmpeg-notices: SOURCE of alpha lists no component and does not say "components: none"'
case_dir component-short
edit notices/gamma/SOURCE 's/ BSD-3-Clause$//'
check
want component-short 1 '' 'ffmpeg-notices: SOURCE of gamma has a component line that is not "component <path> <origin> <spdx>"'

# Rust leaves the commit of its standard library and the name of each crate
# in the libraries, with nothing between two paths. Each must be a component
# of an entry on the list. A path that is no Rust source is not read.
RUST=$(printf '%040d' 0 | tr 0 c)
rust() {
	printf '\001/rustc/%s/library/std/src/rt.rssrc/vendor/epsilon-1.2.3/src/a.rs/rust/deps/zeta_x-0.4.0+z.1/src/lib.rs\0vendor/eta-1.0.0/src/a.c\0' \
		"$RUST" >>"$C/prefix/linux64/lib/libavcodec.so.62.1.100"
}
case_dir rust-unnoticed
rust
check
want rust-unnoticed 1 '' "ffmpeg-notices: Rust's standard library $RUST of the linux64 archive is a component of no entry in linux64.list
ffmpeg-notices: the crate zeta_x 0.4.0+z.1 of the linux64 archive is a component of no entry in linux64.list"
case_dir rust-noticed
rust
printf '%s\n' "rust-std https://example.invalid/rust.git@$RUST MIT" 'rust-std/crate:zeta_x@0.4.0+z.1 crates.io MIT' >"$C/rust"
sed 's/^/component /' "$C/rust" >>"$C/notices/gamma/SOURCE"
sed 's/^/=== /; s/$/\nsome text/' "$C/rust" >>"$C/notices/gamma/THIRD-PARTY"
check
want rust-noticed 0 '' ''
# Another version, or an entry of the other list alone, is no notice.
case_dir rust-other
printf '/cargo/registry/src/index.crates.io-0/epsilon-1.2.30/src/lib.rs' >>"$C/prefix/linuxarm64/lib/libavcodec.so.62.1.100"
sed 's/epsilon@1.2.3 /epsilon@1.2.30 /' "$C/notices/gamma/SOURCE" | grep epsilon >>"$C/notices/beta/SOURCE"
sed 's/epsilon@1.2.3 /epsilon@1.2.30 /' "$C/notices/gamma/THIRD-PARTY" >"$C/notices/beta/THIRD-PARTY"
run check arm64 "$C/prefix/linuxarm64" "$C/notices"
want rust-other 1 '' 'ffmpeg-notices: the crate epsilon 1.2.30 of the linuxarm64 archive is a component of no entry in linuxarm64.list'
# A grep that cannot search (one without -P, a limit of PCRE) is no "none
# found". The stub fails the search with one option, and is grep otherwise.
for o in P E; do
	case_dir "rust-unread-$o"
	rust
	mkdir "$C/bin"
	cat >"$C/bin/grep" <<STUB
#!/bin/sh
for a in "\$@"; do
	case \$a in
	-*$o) echo 'grep: $C: cannot search' >&2; exit 2 ;;
	esac
done
exec $(command -v grep) "\$@"
STUB
	chmod +x "$C/bin/grep"
	got=$PATH
	PATH=$C/bin:$PATH
	check
	PATH=$got
	want "rust-unread-$o" 1 '' 'ffmpeg-notices: the Rust paths of the linux64 archive cannot be read'
done

# An entry with no flag of FFmpeg's configure, beta, dropped from the list:
# nothing in the archive names it, so only the digest misses it. Its folder
# may go with it, or stay, named by the other target's list.
CHANGED='ffmpeg-notices: linux64.list is not as it was derived: an entry was dropped, added or changed; run scripts/ffmpeg-notices.sh derive --verify amd64'
case_dir dropped
edit notices/linux64.list '/^beta /d'
rm -r "$C/notices/beta"
check
want dropped 1 '' "$CHANGED"
case_dir dropped-other-lists
sed -n '/^beta /p' "$C/notices/linux64.list" >>"$C/notices/linuxarm64.list"
edit notices/linux64.list '/^beta /d'
check
want dropped-other-lists 1 '' "$CHANGED"
run check arm64 "$C/prefix/linuxarm64" "$C/notices"
want added 1 '' "$(printf '%s\n' "$CHANGED" | sed 's/linux64/linuxarm64/; s/amd64/arm64/')"
case_dir changed-commit
edit notices/linux64.list 's/ v2.0.0$/ v2.0.1/'
edit notices/beta/SOURCE 's/^commit .*/commit v2.0.1/'
check
want changed-commit 1 '' "$CHANGED"
# A new pin whose name and sha256 were written over the old list's.
case_dir new-pin
edit scripts/ffmpeg-dev.sh "s/$A64/$B64/"
edit notices/linux64.list "s/^# sha256 .*/# sha256 $B64/"
check
want new-pin 1 '' "$CHANGED"
case_dir no-derived
edit notices/linux64.list '/^# derived/d'
check
want no-derived 1 '' 'ffmpeg-notices: linux64.list has no "# derived" line'
# The order of the entries, the licences and the encoders are a person's.
case_dir reordered
{
	sed '/^[a-z]* .*https/d; s/^encoders:.*/encoders: libx264/' "$C/notices/linux64.list"
	sed -n '/^[a-z]* .*https/p' "$C/notices/linux64.list" | sed 's/^alpha MIT/alpha ISC/' | sort -r
} >"$C/list"
mv "$C/list" "$C/notices/linux64.list"
check
want reordered 0 '' ''

case_dir stray-folder
cp -R "$C/notices/alpha" "$C/notices/bar"
check
want stray-folder 1 '' 'ffmpeg-notices: a notice for bar is listed nowhere'

ANOTHER='ffmpeg-notices: linux64.list was derived from another archive; run scripts/ffmpeg-notices.sh derive amd64'
case_dir other-sha
edit notices/linux64.list "s/^# sha256 .*/# sha256 $B64/"
check
want other-sha 1 '' "$ANOTHER"
case_dir no-sha
edit notices/linux64.list '/^# sha256/d'
check
want no-sha 1 '' "$ANOTHER"
case_dir other-asset
edit notices/linux64.list 's/^# asset .*/# asset old.tar.xz/'
check
want other-asset 1 '' "$ANOTHER"

case_dir no-encoders
edit notices/linux64.list '/^encoders:/d'
check
want no-encoders 1 '' 'ffmpeg-notices: linux64.list has no encoders: line'
case_dir empty-encoders
edit notices/linux64.list 's/^encoders:.*/encoders: /'
check
want empty-encoders 1 '' "ffmpeg-notices: linux64.list's encoders: line is empty"

# A draft is no list: its licences were not read.
case_dir draft
edit notices/linux64.list 's/^alpha MIT/alpha NOASSERTION/'
check
want draft 1 '' 'ffmpeg-notices: linux64.list gives no licence for alpha'
case_dir short-line
echo 'delta MIT -' >>"$C/notices/linux64.list"
check
want short-line 1 '' 'ffmpeg-notices: linux64.list line 9 is not "<name> <spdx> <flag|-> <source> <commit>"'
case_dir dotdot
edit notices/linux64.list 's/^beta /..\/x /'
check
want dotdot 1 '' 'ffmpeg-notices: linux64.list line 7 is not "<name> <spdx> <flag|-> <source> <commit>"'
case_dir twice
sed -n '/^alpha/p' "$C/notices/linux64.list" >"$C/line"
cat "$C/line" >>"$C/notices/linux64.list"
check
want twice 1 '' 'ffmpeg-notices: linux64.list names alpha twice'
case_dir no-entries
edit notices/linux64.list '/^[a-z]* .*https/d'
check
want no-entries 1 '' 'ffmpeg-notices: linux64.list names no library'
case_dir no-list
rm "$C/notices/linux64.list"
check
want no-list 1 '' 'ffmpeg-notices: linux64.list is missing'

case_dir no-libavutil
rm "$C/prefix/linux64/lib"/*
check
want no-libavutil 1 '' 'ffmpeg-notices: the linux64 archive has no libavutil'
run check amd64 "$C/nosuch" "$C/notices"
want no-prefix 1 '' 'ffmpeg-notices: the linux64 archive has no libavutil'
case_dir no-configure
for f in "$C/prefix/linux64/lib"/*; do
	printf 'ELF\0--enable-libalpha\0' >"$f"
done
check
want no-configure 1 '' 'ffmpeg-notices: the linux64 libavutil holds no configure line'

case_dir no-pin
edit scripts/ffmpeg-dev.sh '/linux64-gpl/d'
check
want no-pin 1 '' 'ffmpeg-notices: scripts/ffmpeg-dev.sh does not pin an archive for amd64'
case_dir odd-asset
edit scripts/ffmpeg-dev.sh 's/linux64-gpl-shared-8.1/win64-gpl-shared-8.1/'
check
want odd-asset 1 '' "ffmpeg-notices: the asset of amd64 is not named ffmpeg-<version>-linux64-<variant>-<FFmpeg's branch>.tar.xz"
# The real pins can be read: this row changes nothing and fetches nothing.
case_dir real-pin
cp "$here/ffmpeg-dev.sh" "$C/scripts/"
for a in amd64 arm64; do
	run check "$a" "$C/prefix/linux64" "$C/notices"
	case $ERR in
	*' was derived from another archive; run scripts/ffmpeg-notices.sh derive '"$a") want "real-pin-$a" 1 '' - ;;
	*) bad "real-pin-$a" "[$ERR]" ;;
	esac
done

# ---------------------------------------------------------------- copy

case_dir copy
run copy amd64 "$C/notices" "$C/out"
want copy 0 '' ''
if [ "$(cd "$C/out" && find . -type f | LC_ALL=C sort)" = './alpha/LICENSE
./alpha/SOURCE
./beta/COPYING
./beta/SOURCE
./gamma/LICENSE.md
./gamma/SOURCE
./gamma/THIRD-PARTY
./linux64.list' ] && diff -r "$C/out/gamma" "$C/notices/gamma" >/dev/null; then
	ok copy-tree
else
	bad copy-tree "[$(cd "$C/out" && find . | LC_ALL=C sort)]"
fi
run copy arm64 "$C/notices" "$C/out-arm64"
want copy-arm64 0 '' ''
got=$(cd "$C/out-arm64" && LC_ALL=C ls | tr '\n' ' ')
[ "$got" = 'alpha gamma linuxarm64.list ' ] && ok copy-arm64-tree || bad copy-arm64-tree "[$got]"
rm -r "$C/notices/beta"
run copy amd64 "$C/notices" "$C/out2"
want copy-missing 1 '' 'ffmpeg-notices: the notice of beta cannot be copied'

# ---------------------------------------------------------------- derive

# recipe: C/recipe, laid out as FFmpeg-Builds: util/vars.sh, and scripts
# with one source, two sources, a tarball, an svn revision, no source, one
# disabled for linuxarm64, and one library built twice.
recipe() {
	mkdir -p "$C/recipe/util" "$C/recipe/scripts.d/20-b"
	cat >"$C/recipe/util/vars.sh" <<'VARS'
#!/bin/bash
[[ $# -ge 2 ]] || exit -1
TARGET="$1"
VARIANT="$2"
shift 2
ADDINS_STR="$*"
ffbuild_ffver() { [[ $ADDINS_STR == 8.1 ]] && echo 801 || echo 0; }
ffbuild_configure() { return 0; }
VARS
	cat >"$C/recipe/scripts.d/10-a.sh" <<'S'
SCRIPT_REPO="https://example.invalid/a.git"
SCRIPT_COMMIT="a1"
ffbuild_enabled() { [[ $VARIANT == gpl* ]] || return -1; (( $(ffbuild_ffver) >= 800 )) || return -1; return 0; }
ffbuild_configure() { echo --enable-liba1 --enable-cuda-llvm; echo --enable-liba2; }
S
	cat >"$C/recipe/scripts.d/15-base.sh" <<'S'
SCRIPT_SKIP="1"
ffbuild_enabled() { return 0; }
S
	cat >"$C/recipe/scripts.d/20-b/10-d.sh" <<'S'
SCRIPT_REPO="https://example.invalid/d.git"
SCRIPT_COMMIT="d1"
ffbuild_enabled() { return 0; }
S
	cat >"$C/recipe/scripts.d/20-b/30-c.sh" <<'S'
SCRIPT_URL="https://example.invalid/c.tar.gz"
SCRIPT_SHA="c5"
ffbuild_enabled() { [[ $TARGET != linuxarm64 ]] || return -1; return 0; }
ffbuild_configure() { echo --enable-libc; }
S
	cat >"$C/recipe/scripts.d/20-b/50-d.sh" <<'S'
SCRIPT_REPO="https://example.invalid/d.git"
SCRIPT_COMMIT="d1"
ffbuild_enabled() { return 0; }
ffbuild_configure() { echo --enable-libd; }
S
	cat >"$C/recipe/scripts.d/50-e.sh" <<'S'
SCRIPT_REPO="https://example.invalid/e-headers.git"
SCRIPT_TAG="v5"
SCRIPT_REPO2="https://example.invalid/e-loader.git"
SCRIPT_COMMIT2="e2"
ffbuild_enabled() { return 0; }
S
	cat >"$C/recipe/scripts.d/50-svn.sh" <<'S'
SCRIPT_REPO="https://example.invalid/svn/trunk"
SCRIPT_REV="7113"
ffbuild_enabled() { return 0; }
S
	cat >"$C/recipe/scripts.d/50-win.sh" <<'S'
SCRIPT_REPO="https://example.invalid/win.git"
SCRIPT_COMMIT="w1"
ffbuild_enabled() { [[ $TARGET == win* ]]; }
S
}
DA='a --enable-liba1,--enable-liba2 https://example.invalid/a.git a1'
DC='c --enable-libc https://example.invalid/c.tar.gz c5'
DD='d --enable-libd https://example.invalid/d.git d1'
DE='e - https://example.invalid/e-headers.git v5'
DE2='e-2 - https://example.invalid/e-loader.git e2'
DS='svn - https://example.invalid/svn/trunk 7113'
NOSRC='ffmpeg-notices: base is enabled and names no source: it is not on the list'

case_dir derive
recipe
run derive --recipe "$C/recipe" amd64
want derive-amd64 0 "# asset ffmpeg-n0.0.0-linux64-gpl-shared-8.1.tar.xz
# sha256 $A64
# recipe https://github.com/FFmpeg-Builds/FFmpeg-Builds local
# derived $(derived linux64 "$A64" local "$DA" "$DC" "$DD" "$DE" "$DE2" "$DS")
encoders:
a NOASSERTION --enable-liba1,--enable-liba2 https://example.invalid/a.git a1
c NOASSERTION --enable-libc https://example.invalid/c.tar.gz c5
d NOASSERTION --enable-libd https://example.invalid/d.git d1
e NOASSERTION - https://example.invalid/e-headers.git v5
e-2 NOASSERTION - https://example.invalid/e-loader.git e2
svn NOASSERTION - https://example.invalid/svn/trunk 7113" "$NOSRC"
printf '%s\n' "$OUT" | sed 's/NOASSERTION/MIT OR Apache-2.0/; s/^encoders:/& libx264/' >"$C/mine.list"
run derive --recipe "$C/recipe" arm64
want derive-arm64 0 "# asset ffmpeg-n0.0.0-linuxarm64-gpl-shared-8.1.tar.xz
# sha256 $B64
# recipe https://github.com/FFmpeg-Builds/FFmpeg-Builds local
# derived $(derived linuxarm64 "$B64" local "$DA" "$DD" "$DE" "$DE2" "$DS")
encoders:
a NOASSERTION --enable-liba1,--enable-liba2 https://example.invalid/a.git a1
d NOASSERTION --enable-libd https://example.invalid/d.git d1
e NOASSERTION - https://example.invalid/e-headers.git v5
e-2 NOASSERTION - https://example.invalid/e-loader.git e2
svn NOASSERTION - https://example.invalid/svn/trunk 7113" "$NOSRC"
# A variable of the caller is not a script's source.
got=$(SCRIPT_REPO=https://example.invalid/env.git SCRIPT_COMMIT=env bash "$C/scripts/ffmpeg-notices.sh" \
	derive --recipe "$C/recipe" arm64 2>/dev/null)
[ "$got" = "$OUT" ] && ok derive-env || bad derive-env "[$got]"

# The licences and the encoders are a person's: they do not differ.
run derive --verify --recipe "$C/recipe" amd64 "$C/mine.list"
want verify 0 '' "$NOSRC"
# A list whose entries are the recipe's is told its digest.
sed '/^# derived/d' "$C/mine.list" >"$C/none.list"
run derive --verify --recipe "$C/recipe" amd64 "$C/none.list"
want verify-no-derived 1 '' "$NOSRC
ffmpeg-notices: linux64.list needs the line: $(sed -n '/^# derived/p' "$C/mine.list")"
edit mine.list 's/ c5$/ c6/'
run derive --verify --recipe "$C/recipe" amd64 "$C/mine.list"
want verify-commit 1 '' "$NOSRC
ffmpeg-notices: linux64.list has c as --enable-libc https://example.invalid/c.tar.gz c6; the recipe gives --enable-libc https://example.invalid/c.tar.gz c5"
edit mine.list 's/ c6$/ c5/; s/^svn /gone /'
run derive --verify --recipe "$C/recipe" amd64 "$C/mine.list"
want verify-names 1 '' "$NOSRC
ffmpeg-notices: linux64.list names gone, which the recipe does not build
ffmpeg-notices: linux64.list lacks svn"
edit mine.list "s/^gone /svn /; s/^# sha256 .*/# sha256 $B64/"
run derive --verify --recipe "$C/recipe" amd64 "$C/mine.list"
want verify-sha 1 '' "$ANOTHER"
run derive --verify --recipe "$C/recipe" amd64 "$C/nosuch.list"
want verify-no-list 1 '' 'ffmpeg-notices: linux64.list is missing'

# The recipe of a git checkout is named by its commit.
case_dir derive-git
recipe
GIT_CONFIG_GLOBAL=/dev/null git -C "$C/recipe" init -q
GIT_CONFIG_GLOBAL=/dev/null git -C "$C/recipe" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false commit -q --allow-empty -m r
rev=$(git -C "$C/recipe" rev-parse HEAD)
run derive --recipe "$C/recipe" amd64
[ "$(printf '%s\n' "$OUT" | sed -n 3p)" = "# recipe https://github.com/FFmpeg-Builds/FFmpeg-Builds $rev" ] &&
	ok derive-git || bad derive-git "[$OUT] [$ERR]"
printf '%s\n' "$OUT" | sed "s/$rev/0000/" >"$C/mine.list"
run derive --verify --recipe "$C/recipe" amd64 "$C/mine.list"
want verify-recipe 1 '' "$NOSRC
ffmpeg-notices: linux64.list was derived from the recipe's commit 0000, not $rev"

# A script that cannot be judged is an error, never a library left out.
case_dir derive-broken
recipe
echo 'ffbuild_enabled() { no_such_helper; }' >"$C/recipe/scripts.d/60-x.sh"
run derive --recipe "$C/recipe" amd64
want derive-broken-enabled 1 '' "$NOSRC
ffmpeg-notices: the recipe script of x cannot be evaluated"
# The same behind a "return -1", which is what a disabled one does: only
# stderr tells them apart.
echo 'ffbuild_enabled() { no_such_helper || return -1; return 0; }' >"$C/recipe/scripts.d/60-x.sh"
run derive --recipe "$C/recipe" amd64
want derive-broken-condition 1 '' "$NOSRC
ffmpeg-notices: the recipe script of x cannot be evaluated"
echo 'if then' >"$C/recipe/scripts.d/60-x.sh"
run derive --recipe "$C/recipe" amd64
want derive-broken-syntax 1 '' "$NOSRC
ffmpeg-notices: the recipe script of x cannot be evaluated"
printf 'SCRIPT_REPO=https://example.invalid/x.git\nffbuild_enabled() { return 0; }\n' >"$C/recipe/scripts.d/60-x.sh"
run derive --recipe "$C/recipe" amd64
want derive-no-commit 1 '' "$NOSRC
ffmpeg-notices: the recipe script of x names a source without its commit"
printf 'SCRIPT_REPO=https://example.invalid/d.git\nSCRIPT_COMMIT=d2\nffbuild_enabled() { return 0; }\n' >"$C/recipe/scripts.d/60-d.sh"
rm "$C/recipe/scripts.d/60-x.sh"
run derive --recipe "$C/recipe" amd64
want derive-two-sources 1 '' "$NOSRC
ffmpeg-notices: two recipe scripts build d from different sources"
run derive --recipe "$C/nosuch" amd64
want derive-no-recipe 1 '' 'ffmpeg-notices: the recipe folder holds no util/vars.sh or no scripts.d'

# ---------------------------------------------------------------- encoders

# call FUNCTION ARGS...: as run, for a function of ostranscoder-probes.sh.
call() {
	# shellcheck disable=SC2016 # expanded by the sh it starts
	if sh -euc '. "$0"; "$@"' "$here/ostranscoder-probes.sh" "$@" >"$T/run.out" 2>"$T/run.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/run.out")
	ERR=$(cat "$T/run.err")
}

case_dir encoders
call required_encoders amd64 "$C/notices/linux64.list"
want encoders-amd64 0 'libx264 libx265 libsvtav1' ''
call required_encoders arm64 "$C/notices/linuxarm64.list"
want encoders-arm64 0 'libx264 libx265' ''
edit notices/linux64.list 's/^encoders:.*/encoders:\tlibx264   libx265 /'
call required_encoders amd64 "$C/notices/linux64.list"
want encoders-spaces 0 'libx264 libx265' ''
edit notices/linux64.list 's/^encoders:.*/encoders: /'
call required_encoders amd64 "$C/notices/linux64.list"
want encoders-empty 1 '' "bundle-ostranscoder: linux64.list's encoders: line is empty"
edit notices/linuxarm64.list 's/^encoders:/# encoders:/'
call required_encoders arm64 "$C/notices/linuxarm64.list"
want encoders-no-line 1 '' 'bundle-ostranscoder: linuxarm64.list has no encoders: line'
call required_encoders amd64 "$C/nosuch/linux64.list"
want encoders-no-list 1 '' 'bundle-ostranscoder: linux64.list is missing'
call required_encoders riscv64 "$C/notices/linux64.list"
want encoders-no-arch 1 '' "bundle-ostranscoder: no FFmpeg archive list for the arch 'riscv64'"

call missing_encoders 'libx264 libx265' 'encoders: libx264 libx265 libsvtav1 h264_nvenc'
want missing-none 0 '' ''
call missing_encoders 'libx264 libx265 libsvtav1' 'encoders: libx265 h264_nvenc'
want missing-two 0 'libx264 libsvtav1' ''
# A name is a whole word.
call missing_encoders 'libx264' 'encoders: libx264rgb'
want missing-prefix 0 'libx264' ''
call missing_encoders 'libx264 libx265' 'encoders:'
want missing-all 0 'libx264 libx265' ''
for l in '' 'libx264' 'usage: libx264'; do
	call missing_encoders libx264 "$l"
	want "missing-no-answer[$l]" 1 '' ''
done

# bundle ANSWER [STATUS]: bundle-ostranscoder.sh amd64 out, in a repository
# whose go "builds" a transcoder that answers -probe encoders with ANSWER,
# and exits STATUS; one that fails when LD_LIBRARY_PATH is set.
bundle() {
	mkdir -p "$C/bin" "$C/cmd/ostranscoder" "$C/internal/transcode/native/font" "$C/third_party"
	cp "$here/bundle-ostranscoder.sh" "$here/ostranscoder-probes.sh" "$C/scripts/"
	echo "echo '$C/prefix/linux64'" >>"$C/scripts/ffmpeg-dev.sh"
	cp -R "$C/notices" "$C/third_party/ffmpeg-notices"
	echo font >"$C/internal/transcode/native/font/LICENSE"
	echo GPL >"$C/prefix/linux64/LICENSE.txt"
	cat >"$C/built" <<BUILT
#!/bin/sh
[ -z "\${LD_LIBRARY_PATH+x}" ] && [ "\$*" = '-probe encoders' ] || exit 9
echo '$1'
exit ${2:-0}
BUILT
	cat >"$C/bin/go" <<'GO'
#!/bin/sh
while [ "$1" != -o ]; do shift; done
cp "$BUILT" "$2" && chmod +x "$2"
GO
	cat >"$C/bin/ldd" <<'LDD'
#!/bin/sh
dir=${LD_LIBRARY_PATH:-$(dirname "$1")/lib}
echo "	libavutil.so.60 => $dir/libavutil.so.60 (0x0)"
LDD
	printf '#!/bin/sh\necho x86_64\n' >"$C/bin/uname"
	chmod +x "$C/bin/go" "$C/bin/ldd" "$C/bin/uname"
	if (cd "$C" && BUILT="$C/built" PATH="$C/bin:$PATH" LD_LIBRARY_PATH="$C/nosuch" \
		sh scripts/bundle-ostranscoder.sh amd64 out) >"$T/run.out" 2>"$T/run.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/run.out")
	ERR=$(cat "$T/run.err")
}

case_dir bundle
bundle 'encoders: libx264 libx265 libsvtav1 h264_nvenc'
want bundle 0 'out/ostranscoder' ''
case_dir bundle-lacks
bundle 'encoders: libx264 h264_nvenc'
want bundle-lacks 1 '' "bundle-ostranscoder: the bundle's transcoder lacks libx265 libsvtav1"
case_dir bundle-odd-answer
bundle 'libx264 libx265 libsvtav1'
want bundle-odd-answer 1 '' "bundle-ostranscoder: the bundle's transcoder does not answer -probe encoders"
case_dir bundle-no-answer
bundle 'encoders: libx264 libx265 libsvtav1' 2
want bundle-no-answer 1 '' "bundle-ostranscoder: the bundle's transcoder does not answer -probe encoders"

# ---------------------------------------------------------------- usage

case_dir usage
USAGE='usage: scripts/ffmpeg-notices.sh derive [--recipe DIR] <amd64|arm64>
       scripts/ffmpeg-notices.sh derive --verify [--recipe DIR] <amd64|arm64> <list>
       scripts/ffmpeg-notices.sh check <amd64|arm64> <prefix> <notices-dir>
       scripts/ffmpeg-notices.sh copy <amd64|arm64> <notices-dir> <outdir>'
run
want usage-none 2 '' "$USAGE"
run list amd64
want usage-command 2 '' "$USAGE"
run check amd64 "$C/prefix/linux64"
want usage-check 2 '' "$USAGE"
run check riscv64 "$C/prefix/linux64" "$C/notices"
want usage-arch 2 '' "$USAGE"
run derive --verify amd64
want usage-verify 2 '' "$USAGE"
run derive amd64 "$C/mine.list"
want usage-derive 2 '' "$USAGE"
run derive --recipe
want usage-recipe 2 '' "$USAGE"

if [ "$failures" -ne 0 ]; then
	echo "$(basename -- "$0"): $failures failed" >&2
	exit 1
fi
echo "$(basename -- "$0"): all passed"
