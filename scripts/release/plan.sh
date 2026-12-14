#!/bin/sh
# The release run's first job and the release gate (R-RL4, R-RL5). It reads
# only the git repository in the current directory, at HEAD, and refuses a
# release that must not be cut, before CI starts. The same file in the
# server and the console (shared.sha256): change it in the console first.
#
# usage: sh scripts/release/plan.sh [--pr | --rehearse]
#   default     the push run on the merge commit at the head of release:
#               F0 F1, the nothing-to-do exit, F2 F4 F5 F6 F7 F8, then
#               release_checks
#   --pr        release-gate, on a pull request's test merge commit: the
#               same without the nothing-to-do exit (a tag at HEAD is F7),
#               and F3 after F2
#   --rehearse  a run started by hand: F0 F1 and release_checks only
#
# env:    RELEASE_MAIN_REF (default origin/main)
#         --pr only: RELEASE_PR_HEAD_REF, RELEASE_PR_HEAD_REPO,
#         GITHUB_REPOSITORY
# stdout: "tag=<v>" and "todo=true" or "todo=false", for $GITHUB_OUTPUT;
#         nothing on a refusal
# stderr: one line "release: ..." on a refusal or a note
# exit:   0 go on, or nothing to do; 1 refused; 2 usage
set -eu

usage='usage: sh scripts/release/plan.sh [--pr | --rehearse]'
mode='release'
case $# in
0) ;;
1)
	case $1 in
	--pr) mode='pr' ;;
	--rehearse) mode='rehearse' ;;
	*)
		echo "$usage" >&2
		exit 2
		;;
	esac
	;;
*)
	echo "$usage" >&2
	exit 2
	;;
esac

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$here/lib.sh"
. "$here/repo.sh"

main_ref=${RELEASE_MAIN_REF:-origin/main}
merge_msg='the head of release is not a merge commit of main: merge the pull request with "Create a merge commit"'

# F0. A shallow merge commit shows no parents, and F2 would blame the merge.
[ "$(git rev-parse --is-shallow-repository 2>/dev/null)" = false ] ||
	fail 'the checkout is shallow: fetch the whole history'

# F1. The version as the tree holds it, less the one newline that ends the
# line: a CR, a space, a byte order mark or a second line is refused. A
# release_version that fails gives an empty or partial version, so F1, and
# its tool's own message is never printed.
nl='
'
v=$(
	release_version 2>/dev/null || :
	printf x
)
v=${v%x}
v=${v%"$nl"}
is_final "$v" || fail 'the version is not vMAJOR.MINOR.PATCH'

if [ "$mode" = rehearse ]; then
	release_checks "$v"
	note "rehearsal of $v: nothing will be published"
	printf 'tag=%s\ntodo=true\n' "$v"
	exit 0
fi

head=$(git rev-parse -q --verify 'HEAD^{commit}' 2>/dev/null) || fail "$merge_msg"

# The nothing-to-do exit: this very commit carries the tag (a re-run of a
# published run). publish's check mode then asks GitHub whether the tag has
# a public release.
if [ "$mode" = release ]; then
	tagged=$(git rev-parse -q --verify "refs/tags/$v^{commit}" 2>/dev/null) || tagged=''
	if [ "$tagged" = "$head" ]; then
		note "$v is already tagged at this commit: nothing to do"
		printf 'tag=%s\ntodo=false\n' "$v"
		exit 0
	fi
fi

# F2. The Merge button's commit: the old head of release, then main's head.
parents=$(git rev-list --parents -n 1 HEAD 2>/dev/null) || parents=''
set -f
# shellcheck disable=SC2086 # split into the commit and its parents
set -- $parents
set +f
[ "$#" -eq 3 ] || fail "$merge_msg"
second=$3

# F3. GitHub has no rule on a pull request's source branch: this is it.
if [ "$mode" = pr ]; then
	if [ "${RELEASE_PR_HEAD_REF:-}" != main ] || [ -z "${GITHUB_REPOSITORY:-}" ] ||
		[ "${RELEASE_PR_HEAD_REPO:-}" != "$GITHUB_REPOSITORY" ]; then
		fail "the pull request's source is not this repository's main"
	fi
fi

# F4, F5, F6. What was merged is main, and release adds nothing to it.
main=$(git rev-parse -q --verify "$main_ref^{commit}" 2>/dev/null) || fail 'main is not in this checkout'
git merge-base --is-ancestor "$second" "$main" 2>/dev/null || fail 'the merged branch is not main'
[ "$(git rev-parse 'HEAD^{tree}')" = "$(git rev-parse "$second^{tree}")" ] ||
	fail 'release holds content that main does not'

# F7, F8. A number is used once, and versions only go up.
if git rev-parse -q --verify "refs/tags/$v" >/dev/null 2>&1; then
	fail "$v is already tagged: bump the version on main"
fi
top=$(git tag -l 'v*' | top_tag)
if [ -n "$top" ] && ! ver_gt "$v" "$top"; then
	fail "$v is not above $top, the highest version tagged"
fi

release_checks "$v"
printf 'tag=%s\ntodo=true\n' "$v"
