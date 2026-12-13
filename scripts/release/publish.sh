#!/bin/sh
# The release run's publish and rehearse jobs (R-RL4). It re-checks what can
# have changed since plan, then creates the tag and the pre-release once,
# with one "gh release create". It builds nothing, and talks to GitHub only
# through gh (lib.sh's reads, the draft deletion, the create). The same file
# in the server and the console (shared.sha256): change it in the console
# first.
#
# usage: sh scripts/release/publish.sh DIR
#   DIR   holds dist/ (the assets and SHA256SUMS) and notes/NOTES.md; not
#         read in check mode
# env:    TAG, GITHUB_SHA, GH_REPO; GH_TOKEN is read by gh alone
#         RELEASE_TODO  "true" or unset: publish mode; "false": check mode;
#                       anything else, the empty string included: refused
#         RELEASE_DRY_RUN=1  publish mode without a write: a refusal from
#                       GitHub's state is reported and the run goes on;
#                       unset: a real run; anything else, the empty string
#                       included: refused
# publish mode:
#   P1  TAG is vMAJOR.MINOR.PATCH
#   P2  DIR/dist holds exactly release_assets TAG, each a regular file
#   P3  SHA256SUMS matches, and names every other file once; NOTES.md exists
#   P4  the head of release is GITHUB_SHA
#   P5  TAG is not tagged, or is tagged at GITHUB_SHA
#   P6  tagged at GITHUB_SHA: a public release of TAG is "already public",
#       exit 0; none is refused (a withdrawn candidate is never published
#       again). Drafts are left alone either way.
#   P7  TAG is above every other final-form tag
#   P8  each draft of TAG is deleted
#   P9  gh release create, as a pre-release that is not Latest
#   P10 the release is public, a pre-release, with every file, and its tag
#       (read from the tag, never from the release) is at GITHUB_SHA
# check mode (plan found TAG at this commit; nothing was built), no write:
#   P1; the tag is still at GITHUB_SHA; then P6
# stderr: "release: ..." lines; stdout: nothing
# exit:   0 published, or already public, or a dry run; 1 refused; 2 usage
set -eu
LC_ALL=C
export LC_ALL

usage='usage: sh scripts/release/publish.sh DIR'
if [ "$#" -ne 1 ] || [ -z "$1" ]; then
	echo "$usage" >&2
	exit 2
fi
dir=$1

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$here/lib.sh"
. "$here/repo.sh"

# One work directory (0700) for gh's stderr, removed on any exit: a refusal,
# a failure or a cancelled run (TERM, INT, HUP).
work=$(mktemp -d 2>/dev/null) || fail 'a work directory cannot be made'
trap 'rm -rf "${work:?}"' EXIT
trap 'exit 1' HUP INT TERM
chmod 0700 "$work"
RELEASE_WORK=$work

if [ -z "${RELEASE_TODO+x}" ]; then
	mode='publish'
else
	case $RELEASE_TODO in
	true) mode='publish' ;;
	false) mode='check' ;;
	*) fail 'the plan job gave no todo' ;;
	esac
fi
if [ -z "${RELEASE_DRY_RUN+x}" ]; then
	dry=0
elif [ "$RELEASE_DRY_RUN" = 1 ]; then
	dry=1
else
	fail 'RELEASE_DRY_RUN is neither 1 nor unset'
fi

tag=${TAG-}
sha=${GITHUB_SHA-}
# P1. tag reaches messages, file names and gh's arguments: [v0-9.] only.
is_final "$tag" || fail 'the version is not vMAJOR.MINOR.PATCH'
case $sha in
'' | *[!0-9a-f]*) fail 'GITHUB_SHA is not a commit' ;;
esac
[ "${#sha}" -eq 40 ] || fail 'GITHUB_SHA is not a commit'
case ${GH_REPO-} in
*/*/* | /* | */ | *[!A-Za-z0-9._/-]*) fail 'GH_REPO is not owner/name' ;;
*/*) ;;
*) fail 'GH_REPO is not owner/name' ;;
esac

# read_gh FUNC ARGS...: R is FUNC's stdout and RS is 0, or RS is 4 for an
# HTTP 404. gh_try has refused any other failure ("GitHub could not be
# read", printed in the subshell): this shell stops too.
read_gh() {
	RS=0
	R=$("$@") || RS=$?
	if [ "$RS" -ne 0 ] && [ "$RS" -ne 4 ]; then
		exit 1
	fi
}

# read_all FUNC ARGS...: read_gh, where a 404 is a failure too.
read_all() {
	read_gh "$@"
	if [ "$RS" -ne 0 ]; then
		fail 'GitHub could not be read'
	fi
}

# stop TEXT: fail, or in a dry run say so and go on.
stop() {
	if [ "$dry" = 1 ]; then
		note "dry run: a real run would stop: $*"
	else
		fail "$*"
	fi
}

withdrawn="$tag is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH"

# P6: R holds gh_releases. A public row of tag is "already public"; drafts
# are never published, and never deleted here.
already_public() {
	public=$(printf '%s\n' "$R" | awk -v t="$tag" '$4 == t && $2 == "false" { print $1 }')
	if [ -n "$public" ]; then
		note "$tag is already public: nothing to do"
		exit 0
	fi
}

if [ "$mode" = check ]; then
	read_gh gh_tag "$tag"
	if [ "$RS" -eq 4 ]; then
		fail "$tag was tagged when the run began and is not now: re-run all jobs"
	fi
	[ "$R" = "commit $sha" ] || fail "$tag is already tagged at another commit"
	read_all gh_releases
	already_public
	fail "$withdrawn"
fi

dist=$dir/dist

# P2. Every file, hidden or not, and nothing else.
built=$(cd "$dist" 2>/dev/null && ls -A) || built=''
[ "$built" = "$(release_assets "$tag")" ] || fail 'the assets are not the expected list'
# The names are release_assets', with no space or glob character.
for f in $built; do
	if [ ! -f "$dist/$f" ] || [ -L "$dist/$f" ]; then
		fail 'an asset is not a regular file'
	fi
done

# P3. The hashes, and each other file named once in SHA256SUMS.
others=$(release_assets "$tag" | grep -vx SHA256SUMS)
named=$(sed 's/^[0-9a-f]\{64\}  //' "$dist/SHA256SUMS" 2>/dev/null | sort)
if ! (cd "$dist" && sha256sum -c SHA256SUMS) >/dev/null 2>&1 || [ "$named" != "$others" ]; then
	fail 'an asset does not match SHA256SUMS'
fi
[ -f "$dir/notes/NOTES.md" ] || fail 'notes/NOTES.md is missing'
count=$(printf '%s\n' "$built" | wc -l | tr -d ' ')

# P4. A newer merge into release supersedes this run.
read_gh gh_tip
if [ "$RS" -ne 0 ] || [ "$R" != "$sha" ]; then
	stop 'release has moved on from this commit: nothing is published'
fi

# P5, P6.
read_gh gh_tag "$tag"
if [ "$RS" -eq 0 ]; then
	if [ "$R" = "commit $sha" ]; then
		read_all gh_releases
		already_public
		stop "$withdrawn"
	else
		stop "$tag is already tagged at another commit"
	fi
fi

# P7. Versions only go up; tag itself is not "another" tag.
read_all gh_tags
top=$(printf '%s\n' "$R" | grep -vxF "refs/tags/$tag" | top_tag)
if [ -n "$top" ] && ! ver_gt "$tag" "$top"; then
	stop "$tag is not above $top, the highest version tagged"
fi

if [ "$dry" = 1 ]; then
	# P8 is skipped: the rehearsal's read-only token does not see drafts.
	note "dry run: would publish $tag at $sha with $count assets"
	exit 0
fi

# P8. A draft of tag is what a failed upload leaves (no tag is made then).
read_all gh_releases
drafts=$(printf '%s\n' "$R" | awk -v t="$tag" '$4 == t && $2 == "true" { print $1 }')
for id in $drafts; do
	case $id in
	*[!0-9]*) fail 'GitHub could not be read' ;;
	esac
	gh api -X DELETE "repos/$GH_REPO/releases/$id" >/dev/null 2>&1 ||
		fail "a draft of $tag could not be deleted: nothing is published"
done

# P9. Only the HTTP status of gh's stderr is shown.
err=$(mktemp "$work/create.XXXXXX" 2>/dev/null) || fail 'GitHub refused the release: nothing is published'
if ! gh release create "$tag" "$dist"/* --repo "$GH_REPO" --target "$sha" --prerelease --latest=false \
	--title "$tag" --notes-file "$dir/notes/NOTES.md" >/dev/null 2>"$err"; then
	status=$(sed -n 's/.*(HTTP \([0-9][0-9][0-9]\)).*/\1/p' "$err" | head -n 1)
	rm -f -- "${err:?}"
	if [ -n "$status" ]; then
		fail "GitHub refused the release (HTTP $status): nothing is published"
	fi
	fail 'GitHub refused the release: nothing is published'
fi
rm -f -- "${err:?}"

# P10.
read_gh gh_release "$tag"
if [ "$RS" -ne 0 ] || [ "$R" != "false true $count" ]; then
	fail 'the published release is not what was built'
fi
read_gh gh_tag "$tag"
if [ "$RS" -ne 0 ] || [ "$R" != "commit $sha" ]; then
	fail 'the published release is not what was built'
fi
note "$tag is published as a pre-release"
