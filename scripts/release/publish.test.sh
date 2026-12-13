#!/bin/sh
# Tests scripts/release/publish.sh (R-RL4, R-RL12) and lib.sh's gh reads
# against fake-gh.sh, which records every write: each row checks the exit
# code, the output and the write calls. No row reaches GitHub. The real gh
# is never run: the fake is first on PATH, a trap "gh" that records any call
# comes second (row real-gh-never-run), and GH_CONFIG_DIR is an empty
# directory, so even a real gh would hold no credentials. GH_TOKEN is a
# dummy value that no row may print (row no-token-printed).
#
# The assets are this repository's release_assets, so the file holds no
# name of its own. The server's release_assets reads
# scripts/release/platforms.txt from the current directory, the repository's
# root in the publish job (which checks out scripts/release alone). Every row
# runs publish.sh in T, so T holds a copy of that file.
#
# usage: sh scripts/release/publish.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

nl='
'
SHA1=$(printf '%040d' 0 | tr 0 1)
SHA2=$(printf '%040d' 0 | tr 0 2)
SHA3=$(printf '%040d' 0 | tr 0 3)
F1='release: the version is not vMAJOR.MINOR.PATCH'
LIST='release: the assets are not the expected list'
SUMS='release: an asset does not match SHA256SUMS'
MOVED='release has moved on from this commit: nothing is published'
ELSEWHERE='v2.0.1 is already tagged at another commit'
WITHDRAWN='v2.0.1 is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH'
PUBLIC='release: v2.0.1 is already public: nothing to do'
UNREAD='release: GitHub could not be read'
NOT_BUILT='release: the published release is not what was built'
NO_TODO='release: the plan job gave no todo'
DONE='release: v2.0.1 is published as a pre-release'

# T as the publish job's checkout: scripts/release/platforms.txt.
mkdir -p "$T/scripts/release"
cp "$SCRIPTS/platforms.txt" "$T/scripts/release/platforms.txt"

# assets V: the release's files, from this repository's repo.sh, read in T.
assets() {
	(
		cd "$T" || exit 1
		. "$SCRIPTS/lib.sh"
		. "$SCRIPTS/repo.sh"
		release_assets "$1"
	)
}
ASSETS=$(assets v2.0.1)
N=$(printf '%s\n' "$ASSETS" | wc -l | tr -d ' ')
LAST=$(printf '%s\n' "$ASSETS" | tail -n 1)

# The fake first on PATH, the trap second; no credentials anywhere.
mkdir -p "$T/fakebin" "$T/trapbin" "$T/gh-config" "$T/tmp"
# RUN_TMP: the TMPDIR of pub and lib; only the TMPDIR rows change it.
# RUN_BIN: the gh pub runs, the fake but in work-gone.
RUN_TMP=$T/tmp
RUN_BIN=$T/fakebin
printf '#!/bin/sh\nexec sh "%s/fake-gh.sh" "$@"\n' "$SCRIPTS" >"$T/fakebin/gh"
printf '#!/bin/sh\necho "$*" >>"%s/real-gh-ran"\nexit 99\n' "$T" >"$T/trapbin/gh"
chmod 0755 "$T/fakebin/gh" "$T/trapbin/gh"
env_set GH_CONFIG_DIR "$T/gh-config"
env_set GH_TOKEN SENTINEL-TOKEN
env_set FAKE_GH "$T/fake"
TOKEN_SEEN=''

# stage [V]: T/rel/dist with the files of release V (default v2.0.1) and a
# correct SHA256SUMS, T/rel/notes/NOTES.md; TAG=V, GITHUB_SHA and GH_REPO
# set, RELEASE_TODO and RELEASE_DRY_RUN unset; the fake's state: tip at
# SHA1, tags v1.1.0, no release, and what a create leaves.
stage() {
	_sv=${1:-v2.0.1}
	_sa=$(assets "$_sv")
	cd "$T" || exit 1
	rm -rf "${T:?}/rel" "${T:?}/fake"
	mkdir -p "$T/rel/dist" "$T/rel/notes" "$T/fake"
	for f in $_sa; do
		if [ "$f" != SHA256SUMS ]; then
			echo "$f" >"$T/rel/dist/$f"
		fi
	done
	_so=$(printf '%s\n' "$_sa" | grep -vx SHA256SUMS)
	# shellcheck disable=SC2086 # one word per name; the names hold no space
	(cd "$T/rel/dist" && LC_ALL=C sha256sum -- $_so >SHA256SUMS)
	echo '- A change.' >"$T/rel/notes/NOTES.md"
	env_set TAG "$_sv"
	env_set GITHUB_SHA "$SHA1"
	env_set GH_REPO o/r
	env_clear RELEASE_TODO RELEASE_DRY_RUN
	echo "$SHA1" >"$T/fake/tip"
	echo refs/tags/v1.1.0 >"$T/fake/tags"
	: >"$T/fake/releases"
	echo "false true $N" >"$T/fake/after"
}

# fake NAME TEXT: the fake's state file NAME holds TEXT and a newline.
fake() {
	printf '%s\n' "$2" >"$T/fake/$1"
}

# pub [DIR]: runs publish.sh DIR (default T/rel); sets CODE, OUT, ERR and
# CALLS, the fake's write log.
pub() {
	if env TMPDIR="$RUN_TMP" PATH="$RUN_BIN:$T/trapbin:$PATH" sh "$SCRIPTS/publish.sh" "${1-$T/rel}" >"$T/pub.out" 2>"$T/pub.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/pub.out")
	ERR=$(cat "$T/pub.err")
	CALLS=''
	if [ -f "$T/fake/calls" ]; then
		CALLS=$(cat "$T/fake/calls")
	fi
	case "$OUT$ERR" in
	*SENTINEL-TOKEN*) TOKEN_SEEN="$TOKEN_SEEN $ROW" ;;
	esac
}

# wantc NAME CODE ERR CALLS: want with an empty stdout, then the calls.
wantc() {
	want "$1" "$2" '' "$3"
	if [ "$CALLS" = "$4" ]; then
		ok "$1 (calls)"
	else
		bad "$1 (calls)" "
  calls: [$CALLS]
  want:  [$4]"
	fi
}

# tmp_empty NAME: ok when nothing is left in TMPDIR, T/tmp.
tmp_empty() {
	left=$(ls -A "$T/tmp")
	if [ -z "$left" ]; then
		ok "$1"
	else
		bad "$1" "[$left]"
		rm -rf "${T:?}/tmp"
		mkdir "$T/tmp"
	fi
}

# The one create of a run that publishes.
files=''
for f in $ASSETS; do
	files="$files $T/rel/dist/$f"
done
CREATE="CREATE v2.0.1$files --repo o/r --target $SHA1 --prerelease --latest=false --title v2.0.1 --notes-file $T/rel/notes/NOTES.md"

ROW=ok
stage
pub
wantc ok 0 "$DONE" "$CREATE"
tmp_empty ok-tmp-empty

ROW=todo-true
stage
env_set RELEASE_TODO true
pub
wantc todo-true 0 "$DONE" "$CREATE"

ROW=usage
stage
if env TMPDIR="$T/tmp" PATH="$T/fakebin:$T/trapbin:$PATH" sh "$SCRIPTS/publish.sh" >"$T/pub.out" 2>"$T/pub.err"; then
	CODE=0
else
	CODE=$?
fi
OUT=$(cat "$T/pub.out")
ERR=$(cat "$T/pub.err")
want usage 2 '' 'usage: sh scripts/release/publish.sh DIR'

for row in 'bad-tag|v2.0.1-rc.1' 'bad-tag-empty|' 'bad-tag-space|v2.0.1 '; do
	ROW=${row%%|*}
	stage
	env_set TAG "${row#*|}"
	pub
	wantc "$ROW" 1 "$F1" ''
done

for row in 'bad-sha|abc' 'bad-sha-upper|AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' "bad-sha-long|${SHA1}1" 'bad-sha-empty|'; do
	ROW=${row%%|*}
	stage
	env_set GITHUB_SHA "${row#*|}"
	pub
	wantc "$ROW" 1 'release: GITHUB_SHA is not a commit' ''
done

for row in 'bad-repo|o' 'bad-repo-three|o/r/x' 'bad-repo-empty-owner|/r' 'bad-repo-empty-name|o/' 'bad-repo-space|o/r x' 'bad-repo-empty|'; do
	ROW=${row%%|*}
	stage
	env_set GH_REPO "${row#*|}"
	pub
	wantc "$ROW" 1 'release: GH_REPO is not owner/name' ''
done

ROW=missing-asset
stage
rm "$T/rel/dist/$LAST"
grep -v "  $LAST\$" "$T/rel/dist/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$T/rel/dist/SHA256SUMS"
pub
wantc missing-asset 1 "$LIST" ''

# platforms.txt is the list: missing, empty or with a line that is not
# "name GOOS GOARCH [VAR=value]", release_assets refuses, and so does P2,
# before any read of GitHub.
PLATFORMS='release: scripts/release/platforms.txt is not a list of platforms'
cp "$T/scripts/release/platforms.txt" "$T/platforms.keep"
for row in 'platforms-missing|' 'platforms-empty|' 'platforms-two-fields|linux-amd64 linux' 'platforms-five-fields|linux-armv6 linux arm GOARM=6 x' 'platforms-bad-name|linux_amd64 linux amd64' 'platforms-glob|linux-* linux amd64' 'platforms-crlf|linux-amd64 linux amd64\r' 'platforms-bad-goos|linux-amd64 Linux amd64' 'platforms-bad-var|linux-armv6 linux arm goarm=6' 'platforms-blank-line|'; do
	ROW=${row%%|*}
	stage
	case $ROW in
	platforms-missing) rm "$T/scripts/release/platforms.txt" ;;
	platforms-empty) : >"$T/scripts/release/platforms.txt" ;;
	*)
		# shellcheck disable=SC2059 # the row's bytes, \r included
		printf "${row#*|}\n" >>"$T/scripts/release/platforms.txt"
		;;
	esac
	pub
	wantc "$ROW" 1 "$PLATFORMS$nl$LIST" ''
	cp "$T/platforms.keep" "$T/scripts/release/platforms.txt"
done

# The list is sorted by release_assets, whatever the order of the file.
ROW=platforms-unsorted
stage
sort -r "$T/platforms.keep" >"$T/scripts/release/platforms.txt"
pub
wantc platforms-unsorted 0 "$DONE" "$CREATE"
cp "$T/platforms.keep" "$T/scripts/release/platforms.txt"

# The server's names (R-RL7): SHA256SUMS and one archive per line of
# platforms.txt, .zip for Windows and .tar.gz for everything else, sorted
# bytewise.
lines=$(wc -l <"$T/platforms.keep" | tr -d ' ')
names_ok=1
[ "$(printf '%s\n' "$ASSETS" | sed -n 1p)" = SHA256SUMS ] || names_ok=0
[ "$N" -eq "$((lines + 1))" ] || names_ok=0
for f in open-streamer-v2.0.1-linux-amd64.tar.gz open-streamer-v2.0.1-linux-arm64.tar.gz \
	open-streamer-v2.0.1-linux-armv6.tar.gz open-streamer-v2.0.1-windows-amd64.zip \
	open-streamer-v2.0.1-darwin-arm64.tar.gz; do
	printf '%s\n' "$ASSETS" | grep -qxF "$f" || names_ok=0
done
if printf '%s\n' "$ASSETS" | grep -q 'windows-.*[.]tar[.]gz$' ||
	printf '%s\n' "$ASSETS" | grep -v '^SHA256SUMS$' | grep -Eqv '^open-streamer-v2[.]0[.]1-[a-z0-9]+-[a-z0-9]+[.](tar[.]gz|zip)$' ||
	! printf '%s\n' "$ASSETS" | LC_ALL=C sort -c 2>/dev/null; then
	names_ok=0
fi
if [ "$names_ok" = 1 ]; then ok assets-names; else bad assets-names "[$ASSETS]"; fi

# The files of another version are not this release's.
ROW=assets-other-version
stage
env_set TAG v2.0.2
pub
wantc assets-other-version 1 "$LIST" ''

ROW=extra-asset
stage
echo x >"$T/rel/dist/stray"
pub
wantc extra-asset 1 "$LIST" ''

ROW=extra-hidden
stage
echo x >"$T/rel/dist/.stray"
pub
wantc extra-hidden 1 "$LIST" ''

ROW=no-dist
stage
rm -rf "${T:?}/rel/dist"
pub
wantc no-dist 1 "$LIST" ''

ROW=tampered
stage
printf x >>"$T/rel/dist/$LAST"
pub
wantc tampered 1 "$SUMS" ''

ROW=sums-short
stage
sed '$d' "$T/rel/dist/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$T/rel/dist/SHA256SUMS"
pub
wantc sums-short 1 "$SUMS" ''

# Every line correct, one twice: the names are not each file once.
ROW=sums-twice
stage
first=$(sed -n '1p' "$T/rel/dist/SHA256SUMS")
printf '%s\n' "$first" >>"$T/rel/dist/SHA256SUMS"
pub
wantc sums-twice 1 "$SUMS" ''

# SHA256SUMS that cannot be read: only the release: line, never the
# reader's own message (it names the file's path).
ROW=sums-unreadable
stage
chmod 000 "$T/rel/dist/SHA256SUMS"
if [ -r "$T/rel/dist/SHA256SUMS" ]; then
	ok 'sums-unreadable (skipped: root reads a 000 file)'
else
	pub
	wantc sums-unreadable 1 "$SUMS" ''
fi
chmod 0600 "$T/rel/dist/SHA256SUMS"

# Only regular files are assets: a directory or a symbolic link with the
# right name is refused before anything reads it.
ROW=sums-dir
stage
rm "$T/rel/dist/SHA256SUMS"
mkdir "$T/rel/dist/SHA256SUMS"
pub
wantc sums-dir 1 'release: an asset is not a regular file' ''

ROW=asset-dir
stage
rm "$T/rel/dist/$LAST"
mkdir "$T/rel/dist/$LAST"
pub
wantc asset-dir 1 'release: an asset is not a regular file' ''

ROW=asset-symlink
stage
mv "$T/rel/dist/$LAST" "$T/outside"
ln -s "$T/outside" "$T/rel/dist/$LAST"
pub
wantc asset-symlink 1 'release: an asset is not a regular file' ''
rm -f "$T/outside"

ROW=sums-missing
stage
rm "$T/rel/dist/SHA256SUMS"
pub
wantc sums-missing 1 "$LIST" ''

# SHA256SUMS in another order still names each file once.
ROW=sums-reordered
stage
sort -r "$T/rel/dist/SHA256SUMS" >"$T/sums" && mv "$T/sums" "$T/rel/dist/SHA256SUMS"
pub
wantc sums-reordered 0 "$DONE" "$CREATE"

ROW=no-notes
stage
rm "$T/rel/notes/NOTES.md"
pub
wantc no-notes 1 'release: notes/NOTES.md is missing' ''

ROW=tip-moved
stage
fake tip "$SHA2"
pub
wantc tip-moved 1 "release: $MOVED" ''

ROW=tip-gone
stage
rm "$T/fake/tip"
pub
wantc tip-gone 1 "release: $MOVED" ''

ROW=tag-raced
stage
fake tag-v2.0.1 "commit $SHA2"
pub
wantc tag-raced 1 "release: $ELSEWHERE" ''

# An annotated tag names a tag object, so it is "at another commit" even
# when it points at this one: the flow's own tags are lightweight.
ROW=tag-annotated
stage
fake tag-v2.0.1 "tag $SHA3"
pub
wantc tag-annotated 1 "release: $ELSEWHERE" ''

ROW=already-public
stage
fake tag-v2.0.1 "commit $SHA1"
fake releases "7 false true v2.0.1"
pub
wantc already-public 0 "$PUBLIC" ''

ROW=draft-left
stage
fake releases "8 true false v2.0.1${nl}9 true false v2.0.1"
pub
wantc draft-left 0 "$DONE" "DELETE 8${nl}DELETE 9${nl}$CREATE"

ROW=draft-beside-public
stage
fake tag-v2.0.1 "commit $SHA1"
fake releases "7 false true v2.0.1${nl}8 true false v2.0.1"
pub
wantc draft-beside-public 0 "$PUBLIC" ''

ROW=other-tag-draft
stage
fake releases "8 true false v2.0.0${nl}9 true false v2.0.10"
pub
wantc other-tag-draft 0 "$DONE" "$CREATE"

# With no tag, P8 deletes the drafts of the tag and never its public release.
ROW=public-without-tag
stage
fake releases "7 false true v2.0.1${nl}8 true false v2.0.1"
pub
wantc public-without-tag 0 "$DONE" "DELETE 8${nl}$CREATE"

ROW=delete-fails
stage
fake releases "8 true false v2.0.1${nl}9 true false v2.0.1"
fake delete-fails 500
pub
wantc delete-fails 1 'release: a draft of v2.0.1 could not be deleted: nothing is published' 'DELETE 8'

ROW=backwards
stage
fake tags "refs/tags/v1.1.0${nl}refs/tags/v2.0.5"
pub
wantc backwards 1 'release: v2.0.1 is not above v2.0.5, the highest version tagged' ''

ROW=backwards-minor
stage v2.9.5
fake tags "refs/tags/v2.10.0${nl}refs/tags/v2.9.0"
pub
want backwards-minor 1 '' 'release: v2.9.5 is not above v2.10.0, the highest version tagged'

ROW=other-tags-ignored
stage
fake tags "refs/tags/v1.1.0${nl}refs/tags/v3.0.0-rc.1${nl}refs/tags/vfoo"
pub
wantc other-tags-ignored 0 "$DONE" "$CREATE"

ROW=tag-here-no-release
stage
fake tag-v2.0.1 "commit $SHA1"
fake tags "refs/tags/v1.1.0${nl}refs/tags/v2.0.1"
pub
wantc tag-here-no-release 1 "release: $WITHDRAWN" ''

ROW=tag-here-draft-only
stage
fake tag-v2.0.1 "commit $SHA1"
fake tags "refs/tags/v1.1.0${nl}refs/tags/v2.0.1"
fake releases "8 true false v2.0.1"
pub
wantc tag-here-draft-only 1 "release: $WITHDRAWN" ''

# A public release of another tag is not this one's.
ROW=tag-here-other-public
stage
fake tag-v2.0.1 "commit $SHA1"
fake releases "7 false true v2.0.10${nl}6 false false v2.0.0"
pub
wantc tag-here-other-public 1 "release: $WITHDRAWN" ''

for row in 'read-fails|500' 'read-forbidden|403'; do
	ROW=${row%%|*}
	stage
	fake break "${row#*|}"
	pub
	wantc "$ROW" 1 "$UNREAD" ''
	tmp_empty "$ROW (tmp empty)"
	case $ERR in
	*HTTP*) bad "$ROW (no HTTP)" "[$ERR]" ;;
	*) ok "$ROW (no HTTP)" ;;
	esac
done

# A 404 for a list is a failure to read, never an empty list: a missing
# list of tags would skip P7, a missing list of releases P6 and P8.
ROW=tags-404
stage
fake tags 404
pub
wantc tags-404 1 "$UNREAD" ''

ROW=releases-404
stage
fake tag-v2.0.1 "commit $SHA1"
fake releases 404
pub
wantc releases-404 1 "$UNREAD" ''

ROW=releases-404-drafts
stage
fake releases 404
pub
wantc releases-404-drafts 1 "$UNREAD" ''

for status in 404 403; do
	ROW=create-fails-$status
	stage
	fake create-fails "$status"
	pub
	wantc "$ROW" 1 "release: GitHub refused the release (HTTP $status): nothing is published" "$CREATE"
done

ROW=create-fails-no-status
stage
: >"$T/fake/create-fails"
pub
wantc create-fails-no-status 1 'release: GitHub refused the release: nothing is published' "$CREATE"

ROW=after-wrong
stage
fake after "false false $N"
pub
wantc after-wrong 1 "$NOT_BUILT" "$CREATE"

ROW=after-short
stage
fake after "false true $((N - 1))"
pub
wantc after-short 1 "$NOT_BUILT" "$CREATE"

ROW=after-draft
stage
fake after "true true $N"
pub
wantc after-draft 1 "$NOT_BUILT" "$CREATE"

ROW=after-gone
stage
rm "$T/fake/after"
pub
wantc after-gone 1 "$NOT_BUILT" "$CREATE"

# The tag appeared at another commit between P5 and P9, and GitHub ignored
# --target (facts, item 6).
ROW=create-target-ignored
stage
fake create-tag "commit $SHA2"
pub
wantc create-target-ignored 1 "$NOT_BUILT" "$CREATE"

for row in 'todo-empty|' 'todo-garbled|yes' 'todo-upper|TRUE'; do
	ROW=${row%%|*}
	stage
	rm -rf "${T:?}/rel"
	env_set RELEASE_TODO "${row#*|}"
	pub
	wantc "$ROW" 1 "$NO_TODO" ''
done

# check mode: nothing was built, and DIR is not read.
check_stage() {
	stage
	rm -rf "${T:?}/rel"
	env_set RELEASE_TODO false
}

ROW=check-public
check_stage
fake tag-v2.0.1 "commit $SHA1"
fake releases "7 false true v2.0.1"
pub
wantc check-public 0 "$PUBLIC" ''

ROW=check-no-release
check_stage
fake tag-v2.0.1 "commit $SHA1"
pub
wantc check-no-release 1 "release: $WITHDRAWN" ''

ROW=check-draft-only
check_stage
fake tag-v2.0.1 "commit $SHA1"
fake releases "8 true false v2.0.1"
pub
wantc check-draft-only 1 "release: $WITHDRAWN" ''

ROW=check-tag-elsewhere
check_stage
fake tag-v2.0.1 "commit $SHA2"
fake releases "7 false true v2.0.1"
pub
wantc check-tag-elsewhere 1 "release: $ELSEWHERE" ''

ROW=check-tag-gone
check_stage
pub
wantc check-tag-gone 1 'release: v2.0.1 was tagged when the run began and is not now: re-run all jobs' ''

ROW=check-releases-404
check_stage
fake tag-v2.0.1 "commit $SHA1"
fake releases 404
pub
wantc check-releases-404 1 "$UNREAD" ''

ROW=check-read-fails
check_stage
fake break 500
pub
wantc check-read-fails 1 "$UNREAD" ''

ROW=check-tip-moved
check_stage
fake tip "$SHA2"
fake tag-v2.0.1 "commit $SHA1"
fake releases "7 false true v2.0.1"
pub
wantc check-tip-moved 0 "$PUBLIC" ''

ROW=check-bad-tag
check_stage
env_set TAG v2.0
pub
wantc check-bad-tag 1 "$F1" ''

# The dry run: the built files are judged for real, GitHub is read, and a
# refusal is reported without stopping. Nothing is written.
dry_stage() {
	stage
	env_set RELEASE_DRY_RUN 1
}
WOULD="release: dry run: would publish v2.0.1 at $SHA1 with $N assets"
STOP='release: dry run: a real run would stop:'

ROW=dry-run
dry_stage
fake releases "8 true false v2.0.1"
pub
wantc dry-run 0 "$WOULD" ''

ROW=dry-run-tip-moved
dry_stage
fake tip "$SHA2"
pub
wantc dry-run-tip-moved 0 "$STOP $MOVED$nl$WOULD" ''

ROW=dry-run-tag-elsewhere
dry_stage
fake tip "$SHA2"
fake tag-v2.0.1 "commit $SHA2"
fake releases "7 false false v2.0.1"
pub
wantc dry-run-tag-elsewhere 0 "$STOP $MOVED$nl$STOP $ELSEWHERE$nl$WOULD" ''

# The tag is listed among the tags, and P7 does not count it as another.
ROW=dry-run-withdrawn
dry_stage
fake tag-v2.0.1 "commit $SHA1"
fake tags "refs/tags/v1.1.0${nl}refs/tags/v2.0.1"
pub
wantc dry-run-withdrawn 0 "$STOP $WITHDRAWN$nl$WOULD" ''

ROW=dry-run-public
dry_stage
fake tag-v2.0.1 "commit $SHA1"
fake releases "7 false true v2.0.1"
pub
wantc dry-run-public 0 "$PUBLIC" ''

ROW=dry-run-backwards
dry_stage
fake tags "refs/tags/v2.0.5"
pub
wantc dry-run-backwards 0 "$STOP v2.0.1 is not above v2.0.5, the highest version tagged$nl$WOULD" ''

ROW=dry-run-tampered
dry_stage
printf x >>"$T/rel/dist/$LAST"
pub
wantc dry-run-tampered 1 "$SUMS" ''

ROW=dry-run-read-fails
dry_stage
fake break 500
pub
wantc dry-run-read-fails 1 "$UNREAD" ''

ROW=dry-run-garbled
stage
env_set RELEASE_DRY_RUN yes
pub
wantc dry-run-garbled 1 'release: RELEASE_DRY_RUN is neither 1 nor unset' ''

# An empty value is set, not unset: refused, as an empty RELEASE_TODO is.
ROW=dry-run-empty
stage
env_set RELEASE_DRY_RUN ''
pub
wantc dry-run-empty 1 'release: RELEASE_DRY_RUN is neither 1 nor unset' ''

# lib.sh's gh reads, through the fake.
# lib ARGS...: runs ARGS in a subshell that sourced lib.sh, with the fake on
# PATH; sets CODE, OUT, ERR.
lib() {
	if env TMPDIR="$RUN_TMP" PATH="$T/fakebin:$T/trapbin:$PATH" sh -c '. "$1/lib.sh"; shift; "$@"' sh "$SCRIPTS" "$@" >"$T/lib.out" 2>"$T/lib.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/lib.out")
	ERR=$(cat "$T/lib.err")
	case "$OUT$ERR" in
	*SENTINEL-TOKEN*) TOKEN_SEEN="$TOKEN_SEEN $ROW" ;;
	esac
}

ROW=gh-tag
stage
fake tag-v2.0.1 "commit $SHA1"
lib gh_tag v2.0.1
want gh-tag 0 "commit $SHA1" ''

ROW=gh-tag-404
stage
lib gh_tag v2.0.1
want gh-tag-404 4 '' ''

ROW=gh-tip
stage
lib gh_tip
want gh-tip 0 "$SHA1" ''

ROW=gh-tags
stage
fake tags "refs/tags/v1.1.0${nl}refs/tags/v2.0.0"
lib gh_tags
want gh-tags 0 "refs/tags/v1.1.0${nl}refs/tags/v2.0.0" ''

ROW=gh-tags-404
stage
fake tags 404
lib gh_tags
want gh-tags-404 4 '' ''

ROW=gh-releases
stage
fake releases "7 false true v2.0.0"
lib gh_releases
want gh-releases 0 '7 false true v2.0.0' ''

ROW=gh-release
stage
lib gh_release v2.0.1
want gh-release 0 "false true $N" ''

ROW=gh-release-404
stage
rm "$T/fake/after"
lib gh_release v2.0.1
want gh-release-404 4 '' ''

ROW=gh-read-fails
stage
fake break 502
lib gh_tag v2.0.1
want gh-read-fails 1 '' "$UNREAD"

# The fake refuses an argument list it does not know (exit 97); gh_try
# reads that as a failure, not as "no such thing".
ROW=gh-unexpected
stage
lib gh_try api "repos/o/r/nothing"
want gh-unexpected 1 '' "$UNREAD"

# gh_latest: the k-th read prints the k-th line, the last one repeats, and
# "404" answers HTTP 404 (promoted.sh's retry, in the server).
ROW=gh-latest
stage
printf '404\nv2.0.0\nv2.0.1\n' >"$T/fake/latest"
got=''
for i in 1 2 3 4; do
	lib gh_latest
	got="$got$i=$CODE:$OUT "
done
if [ "$got" = '1=4: 2=0:v2.0.0 3=0:v2.0.1 4=0:v2.0.1 ' ]; then
	ok gh-latest
else
	bad gh-latest "[$got]"
fi

ROW=gh-latest-404
stage
lib gh_latest
want gh-latest-404 4 '' ''

# The fake answers only for GH_REPO.
ROW=gh-other-repo
stage
env_set GH_REPO x/y
lib gh_try api repos/o/r/git/ref/heads/release --jq .object.sha
want gh-other-repo 1 '' "$UNREAD"

# A TMPDIR that is missing or not writable: mktemp's own message names the
# directory, so only the release: line is printed.
ROW=tmpdir-missing
stage
RUN_TMP=$T/nosuch
pub
RUN_TMP=$T/tmp
wantc tmpdir-missing 1 'release: a work directory cannot be made' ''

ROW=tmpdir-readonly
stage
mkdir -p "$T/ro"
chmod 0500 "$T/ro"
if [ -w "$T/ro" ]; then
	ok 'tmpdir-readonly (skipped: root writes to a 0500 directory)'
else
	RUN_TMP=$T/ro
	pub
	RUN_TMP=$T/tmp
	wantc tmpdir-readonly 1 'release: a work directory cannot be made' ''
fi
chmod 0700 "$T/ro"

# lib.sh alone, outside publish.sh: its gh stderr file goes in TMPDIR.
ROW=lib-tmpdir-missing
stage
fake tag-v2.0.1 "commit $SHA1"
RUN_TMP=$T/nosuch
lib gh_tag v2.0.1
RUN_TMP=$T/tmp
want lib-tmpdir-missing 1 '' "$UNREAD"

# Under publish.sh: in RELEASE_WORK.
ROW=lib-work-missing
stage
fake tag-v2.0.1 "commit $SHA1"
env_set RELEASE_WORK "$T/nosuch"
lib gh_tag v2.0.1
env_clear RELEASE_WORK
want lib-work-missing 1 '' "$UNREAD"

# The work directory gone before the create (the DELETE of a draft is the
# last gh call before it): the create's mktemp fails, and only the release:
# line is printed.
ROW=work-gone
stage
fake releases "8 true false v2.0.1"
mkdir -p "$T/gonebin"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\nsh "%s/fake-gh.sh" "$@"\nc=$?\nif [ "$2" = -X ] && [ "$3" = DELETE ]; then\n\td="%s/tmp"\n\trm -rf "${d:?}"/tmp.*\nfi\nexit "$c"\n' "$SCRIPTS" "$T" >"$T/gonebin/gh"
chmod 0755 "$T/gonebin/gh"
RUN_BIN=$T/gonebin
pub
RUN_BIN=$T/fakebin
wantc work-gone 1 'release: GitHub refused the release: nothing is published' 'DELETE 8'

# A run cancelled while gh runs (the runner signals every process of the
# step): the gh stand-in writes to stderr, then sends TERM to its parent, the
# shell that runs gh_try, and to publish.sh itself. Nothing is left in TMPDIR.
ROW=cancelled
stage
mkdir -p "$T/hangbin"
rm -f "$T/hang.pid"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\necho "gh: some error text" >&2\ni=0\nwhile [ ! -s "%s/hang.pid" ] && [ "$i" -lt 20 ]; do\n\tsleep 1\n\ti=$((i + 1))\ndone\nkill -TERM "$(cat "%s/hang.pid")" "$PPID"\nexit 1\n' "$T" "$T" >"$T/hangbin/gh"
chmod 0755 "$T/hangbin/gh"
env TMPDIR="$T/tmp" PATH="$T/hangbin:$T/trapbin:$PATH" sh "$SCRIPTS/publish.sh" "$T/rel" >"$T/pub.out" 2>"$T/pub.err" &
echo "$!" >"$T/hang.pid"
if wait "$!"; then
	CODE=0
else
	CODE=$?
fi
want cancelled 1 - -
tmp_empty cancelled-tmp-empty

# The same during the create, which publish.sh runs itself: the stand-in
# answers every read through the fake and stops at "release create".
ROW=cancelled-create
stage
rm -f "$T/hang.pid"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\nif [ "$1" != release ]; then\n\texec sh "%s/fake-gh.sh" "$@"\nfi\necho "gh: some error text" >&2\ni=0\nwhile [ ! -s "%s/hang.pid" ] && [ "$i" -lt 20 ]; do\n\tsleep 1\n\ti=$((i + 1))\ndone\nkill -TERM "$(cat "%s/hang.pid")" "$PPID"\nexit 1\n' "$SCRIPTS" "$T" "$T" >"$T/hangbin/gh"
env TMPDIR="$T/tmp" PATH="$T/hangbin:$T/trapbin:$PATH" sh "$SCRIPTS/publish.sh" "$T/rel" >"$T/pub.out" 2>"$T/pub.err" &
echo "$!" >"$T/hang.pid"
if wait "$!"; then
	CODE=0
else
	CODE=$?
fi
want cancelled-create 1 - -
tmp_empty cancelled-create-tmp-empty

tmp_empty tmp-empty-at-end

if [ -z "$TOKEN_SEEN" ]; then
	ok no-token-printed
else
	bad no-token-printed "in:$TOKEN_SEEN"
fi

if [ ! -e "$T/real-gh-ran" ]; then
	ok real-gh-never-run
else
	bad real-gh-never-run "$(cat "$T/real-gh-ran")"
fi

finish
