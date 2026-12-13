#!/bin/sh
# The Promoted workflow's check (R-RL9): the user has turned the
# pre-release TAG into a release. It only reads GitHub, through lib.sh's
# gh reads, and writes nothing: promotion is the user's act. M6c's docs job
# runs after it and takes its tag.
#
# usage: sh scripts/release/promoted.sh
# env:    TAG, GH_REPO; GH_TOKEN is read by gh alone
#         RELEASE_RETRY_SLEEP  seconds between two reads of Latest; unset: 5
#                       (the tests set 0); anything but digits, the empty
#                       string included: refused
# checks, in order:
#   TAG is vMAJOR.MINOR.PATCH
#   TAG has a release (gh_release), which is neither a draft nor a
#   pre-release
#   when TAG is above every other promoted release (gh_releases' rows with
#   draft and prerelease false and a tag of the final form), Latest names
#   it: gh_latest is read up to 6 times, RELEASE_RETRY_SLEEP apart, until it
#   does; a 404 counts as "not yet". /releases/latest lagged a few seconds
#   after the trial's promotion (facts §T9). An older release promoted late
#   need not be Latest.
# stdout: "tag=<TAG>" for $GITHUB_OUTPUT, only when every check passed
# stderr: "release: ..." lines
# exit:   0 promoted; 1 refused
set -eu
LC_ALL=C
export LC_ALL

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$here/lib.sh"

# One work directory (0700) for gh's stderr, removed on any exit: a refusal,
# a failure or a cancelled run (TERM, INT, HUP). As publish.sh's.
work=$(mktemp -d 2>/dev/null) || fail 'a work directory cannot be made'
trap 'rm -rf "${work:?}"' EXIT
trap 'exit 1' HUP INT TERM
chmod 0700 "$work"
RELEASE_WORK=$work

tag=${TAG-}
# tag reaches messages, gh's arguments and GITHUB_OUTPUT: [v0-9.] only.
is_final "$tag" || fail 'the version is not vMAJOR.MINOR.PATCH'
case ${GH_REPO-} in
*/*/* | /* | */ | *[!A-Za-z0-9._/-]*) fail 'GH_REPO is not owner/name' ;;
*/*) ;;
*) fail 'GH_REPO is not owner/name' ;;
esac
pause=${RELEASE_RETRY_SLEEP-5}
case $pause in
'' | *[!0-9]*) fail 'RELEASE_RETRY_SLEEP is not a number of seconds' ;;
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

read_gh gh_release "$tag"
if [ "$RS" -eq 4 ]; then
	fail "$tag has no release"
fi
# Two flags and a count of assets, or GitHub answered something else.
printf '%s\n' "$R" | grep -Eqx '(true|false) (true|false) [0-9]+' || fail 'GitHub could not be read'
case $R in
'false false '*) ;;
*) fail "$tag is not promoted: it is still a pre-release or a draft" ;;
esac

# A 404 for the list is a failure to read, never an empty list.
read_gh gh_releases
if [ "$RS" -ne 0 ]; then
	fail 'GitHub could not be read'
fi
higher=$(printf '%s\n' "$R" | awk '$2 == "false" && $3 == "false" { print $4 }' | grep -vxF "$tag" | top_tag)
if [ -n "$higher" ] && ! ver_gt "$tag" "$higher"; then
	note "$tag is promoted; $higher is higher, so Latest is not checked"
	printf 'tag=%s\n' "$tag"
	exit 0
fi

latest=none
n=1
while :; do
	read_gh gh_latest
	if [ "$RS" -eq 0 ]; then
		latest=$R
		if [ "$latest" = "$tag" ]; then
			note "$tag is promoted and is the latest release"
			printf 'tag=%s\n' "$tag"
			exit 0
		fi
	else
		latest=none
	fi
	if [ "$n" -ge 6 ]; then
		break
	fi
	n=$((n + 1))
	sleep "$pause"
done
# Only a tag of the final form is quoted: GitHub's text never reaches the
# message as it is.
if [ "$latest" != none ] && ! is_final "$latest"; then
	latest='another tag'
fi
fail "$tag is promoted but Latest is $latest: edit the release, tick \"Set as the latest release\", then run this again"
