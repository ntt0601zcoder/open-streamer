#!/bin/sh
# Tests scripts/release/plan.sh (R-RL5, R-RL12): each row builds a throw-away
# git repository and checks the exit code, stdout and stderr exactly.
#
# usage: sh scripts/release/plan.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

nl='
'
P="tag=v2.0.1${nl}todo=true"
F0='release: the checkout is shallow: fetch the whole history'
F1='release: the version is not vMAJOR.MINOR.PATCH'
F2='release: the head of release is not a merge commit of main: merge the pull request with "Create a merge commit"'
F3="release: the pull request's source is not this repository's main"
F4='release: main is not in this checkout'
F5='release: the merged branch is not main'
F6='release: release holds content that main does not'
F7='release: v2.0.1 is already tagged: bump the version on main'
F9='release: console.lock does not pin a release'
F12='release: docs/releases/v2.0.1.md is missing: rename docs/releases/unreleased.md in the bump pull request'
USAGE='usage: sh scripts/release/plan.sh [--pr | --rehearse]'

# pr_env REF REPO GHREPO: the three --pr variables, exported; pr_clear
# unsets them (testlib.sh's rule: no assignment in front of a function).
pr_env() {
	env_set RELEASE_PR_HEAD_REF "$1"
	env_set RELEASE_PR_HEAD_REPO "$2"
	env_set GITHUB_REPOSITORY "$3"
}
pr_clear() {
	env_clear RELEASE_PR_HEAD_REF RELEASE_PR_HEAD_REPO GITHUB_REPOSITORY
}

# lock_bump LOCK V: bump V with console.lock pinning LOCK (fixture.sh reads
# LOCK; testlib.sh's rule: no assignment in front of a function). LOCK is
# cleared first, so a value from the caller's environment never reaches a
# row.
env_clear LOCK
lock_bump() {
	env_set LOCK "$1"
	bump "$2"
	env_clear LOCK
}

# commit_on BRANCH FILE: one commit on BRANCH adding FILE.
commit_on() {
	git checkout -q "$1"
	echo "$2" >"$2"
	git add "$2"
	git commit -q -m "$2"
}

new_repo
bump v2.0.1
merge_main
plan
want ok 0 "$P" ''

# F1: the version's form. raw writes VERSION as TEXT and one newline.
for row in 'rc|v2.0.1-rc.1' 'two-parts|v2.0' 'leading-zero|v2.01.0' 'v-twice|vv2.0.1' 'no-v|2.0.1' 'empty|' 'space|v2.0.1 '; do
	new_repo
	raw "${row#*|}"
	merge_main
	plan
	want "${row%%|*}" 1 '' "$F1"
done

# What a Windows editor leaves: a CR before the newline, a byte order mark,
# a second line. VERSION is read as it is, so is_final and the one-newline
# strip are what refuse them.
new_repo
raw "$(printf 'v2.0.1\r')"
merge_main
plan
want crlf 1 '' "$F1"

new_repo
raw "$(printf '\357\273\277v2.0.1')"
merge_main
plan
want bom 1 '' "$F1"

new_repo
raw "$(printf 'v2.0.1\nv2.0.2')"
merge_main
plan
want two-lines 1 '' "$F1"

# version_bytes FORMAT: VERSION written by printf FORMAT, committed on main
# (raw always ends the file with exactly one newline).
version_bytes() {
	git checkout -q main
	# shellcheck disable=SC2059 # the format is the row's bytes
	printf "$1" >VERSION
	git add -A
	git commit -q -m bytes
}

# Only the one newline that ends the line is stripped: an empty second line
# is F1, and a version with no newline at all is the version.
new_repo
version_bytes 'v2.0.1\n\n'
merge_main
plan
want trailing-blank 1 '' "$F1"

new_repo
printf 'The notes of v2.0.1.\n' >docs/releases/v2.0.1.md # F12's page, which fixture writes for bump
version_bytes 'v2.0.1'
merge_main
plan
want no-final-newline 0 "$P" ''

# No VERSION file: cat fails, F1 is the one line, and cat's own message is
# not printed.
new_repo
bump v2.0.1
git rm -q VERSION
git commit -q -m 'no VERSION'
merge_main
plan
want no-version 1 '' "$F1"
plan --rehearse
want no-version-rehearse 1 '' "$F1"

# The nothing-to-do exit.
new_repo
bump v2.0.1
merge_main
git tag v2.0.1
plan
want nothing-to-do 0 "tag=v2.0.1${nl}todo=false" 'release: v2.0.1 is already tagged at this commit: nothing to do'

new_repo
bump v2.0.1
merge_main
git tag -a -m x v2.0.1
plan
want nothing-to-do-annotated 0 "tag=v2.0.1${nl}todo=false" 'release: v2.0.1 is already tagged at this commit: nothing to do'

# F7 and F8: the tags.
new_repo
git tag v2.0.1
bump v2.0.1
merge_main
plan
want tagged-elsewhere 1 '' "$F7"

new_repo
git tag v2.0.5
bump v2.0.1
merge_main
plan
want backwards 1 '' 'release: v2.0.1 is not above v2.0.5, the highest version tagged'

new_repo
git tag v2.0.9
bump v2.0.10
merge_main
plan
want numeric 0 "tag=v2.0.10${nl}todo=true" ''

new_repo
git tag v2.0.10
bump v2.0.9
merge_main
plan
want numeric-back 1 '' 'release: v2.0.9 is not above v2.0.10, the highest version tagged'

# MINOR compared as a number, and the highest tag kept, not the last listed
# (git tag -l lists v2.10.0 before v2.9.0).
new_repo
git tag v2.9.0
git tag v2.10.0
bump v2.9.5
merge_main
plan
want numeric-minor 1 '' 'release: v2.9.5 is not above v2.10.0, the highest version tagged'

new_repo
git tag v3.0.0-rc.1
git tag vfoo
bump v2.0.1
merge_main
plan
want other-tags-ignored 0 "$P" ''

# top_tag on the refs/tags/... names Task 4's gh_tags gives it.
if OUT=$(
	. "$SCRIPTS/lib.sh"
	printf 'refs/tags/v2.0.9\nrefs/tags/v2.0.10\nrefs/tags/vfoo\n' | top_tag
); then CODE=0; else CODE=$?; fi
ERR=''
want top-tag-refs 0 v2.0.10 ''

# F2: the merge method.
new_repo
bump v2.0.1
git checkout -q release
git merge -q --squash main >/dev/null
git commit -q -m s
plan
want squash 1 '' "$F2"

new_repo
commit_on release direct
plan
want direct-commit 1 '' "$F2"

# x starts before the bump: a branch that contains main would reduce the
# octopus to a merge of x alone.
new_repo
git branch x
bump v2.0.1
commit_on x octo
git checkout -q release
git merge -q --no-ff --no-edit main x >/dev/null
plan
want octopus 1 '' "$F2"

# F2 before F3: a wrong merge shape from a wrong source is blamed on the shape.
new_repo
commit_on release direct
pr_env fix o/r o/r
plan --pr
want pr-not-merge 1 '' "$F2"
pr_clear

# F5, F6: what was merged.
new_repo
git checkout -q -b x main
fixture v2.0.1
git add -A
git commit -q -m x
git checkout -q release
git merge -q --no-ff --no-edit x
plan
want not-main 1 '' "$F5"

new_repo
commit_on release extra
bump v2.0.1
merge_main
plan
want dirty-release 1 '' "$F6"

new_repo
bump v2.0.1
c=$(git rev-parse HEAD)
bump v2.0.2
git checkout -q release
git merge -q --no-ff --no-edit "$c"
plan
want old-main-commit 0 "$P" ''

# F4, F0: the checkout.
new_repo
bump v2.0.1
merge_main
env_set RELEASE_MAIN_REF nosuch
plan
want no-main 1 '' "$F4"
env_clear RELEASE_MAIN_REF

# RELEASE_MAIN_REF unset: plan.sh's own default, origin/main, in a clone.
# testlib.sh's plan always gives main, so plan.sh is run directly here.
new_repo
bump v2.0.1
merge_main
git clone -q "file://$T/repo" "$T/clone"
cd "$T/clone" || exit 1
git checkout -q release
if sh "$SCRIPTS/plan.sh" >"$T/plan.out" 2>"$T/plan.err"; then CODE=0; else CODE=$?; fi
OUT=$(cat "$T/plan.out")
ERR=$(cat "$T/plan.err")
want default-main-ref 0 "$P" ''
cd "$T" || exit 1
rm -rf "${T:?}/clone"

new_repo
bump v2.0.1
merge_main
git clone -q --depth 1 --branch release "file://$T/repo" "$T/shallow"
cd "$T/shallow" || exit 1
plan
want shallow 1 '' "$F0"
cd "$T" || exit 1
rm -rf "${T:?}/shallow"

# F9, F10: the console the server embeds. console.lock must pin a release
# whose MAJOR.MINOR is VERSION's; PATCH numbers are independent (R-RL10).
for row in 'lock-dev|dev' 'lock-none|none' 'lock-rc|v2.0.1-rc.1' "lock-crlf|$(printf 'v2.0.0\r')"; do
	new_repo
	lock_bump "${row#*|}" v2.0.1
	merge_main
	plan
	want "${row%%|*}" 1 '' "$F9"
done

# A version line with no value.
new_repo
bump v2.0.1
printf 'version\nsha256 x\n' >internal/console/console.lock
git commit -q -a -m 'no lock version'
merge_main
plan
want lock-empty 1 '' "$F9"

new_repo
lock_bump v2.1.0 v2.0.1
merge_main
plan
want lock-other-minor 1 '' 'release: console.lock pins v2.1.0, which does not share MAJOR.MINOR with v2.0.1'

new_repo
lock_bump v3.0.0 v2.0.1
merge_main
plan
want lock-other-major 1 '' 'release: console.lock pins v3.0.0, which does not share MAJOR.MINOR with v2.0.1'

# MINOR compared whole: v2.1.0 is not v2.10.0's MINOR.
new_repo
lock_bump v2.1.0 v2.10.0
merge_main
plan
want lock-minor-prefix 1 '' 'release: console.lock pins v2.1.0, which does not share MAJOR.MINOR with v2.10.0'

new_repo
lock_bump v2.0.0 v2.0.5
merge_main
plan
want lock-older-patch 0 "tag=v2.0.5${nl}todo=true" ''

new_repo
lock_bump v2.0.9 v2.0.1
merge_main
plan
want lock-newer-patch 0 "$P" ''

# The first version line counts, as ci.yml reads it.
new_repo
bump v2.0.1
printf 'version v2.0.0\nversion dev\n' >internal/console/console.lock
git commit -q -a -m 'two version lines'
merge_main
plan
want lock-first-line 0 "$P" ''

new_repo
bump v2.0.1
git rm -q internal/console/console.lock
git commit -q -m 'no lock'
merge_main
plan
want lock-missing 1 '' "$F9"

# F12: the version's release notes page (M6c's R-DC6). fixture V writes
# docs/releases/V.md, so every other row has it.
new_repo
bump v2.0.1
git rm -q docs/releases/v2.0.1.md
git commit -qm notes
merge_main
plan
want no-notes 1 '' "$F12"
# The check release-gate (--pr) and a rehearsal refuse it too
# (contribute/release.md).
pr_env main o/r o/r
plan --pr
want pr-no-notes 1 '' "$F12"
pr_clear

new_repo
git rm -q docs/releases/v2.0.0.md
git commit -qm notes
git tag v2.0.0
plan --rehearse
want rehearse-no-notes 1 '' 'release: docs/releases/v2.0.0.md is missing: rename docs/releases/unreleased.md in the bump pull request'

# --pr: the gate on the pull request's test merge commit.
new_repo
bump v2.0.1
merge_main
pr_env main o/r o/r
plan --pr
want pr-ok 0 "$P" ''
pr_env fix o/r o/r
plan --pr
want pr-other-branch 1 '' "$F3"
pr_env main x/r o/r
plan --pr
want pr-fork 1 '' "$F3"
pr_env main '' ''
plan --pr
want pr-repo-empty 1 '' "$F3"
pr_clear
plan --pr
want pr-unset 1 '' "$F3"

new_repo
bump v2.0.1
merge_main
git tag v2.0.1
pr_env main o/r o/r
plan --pr
want pr-tag-at-head 1 '' "$F7"
pr_clear

# --rehearse: F0, F1 and this repository's checks only.
new_repo
git tag v2.0.0
plan --rehearse
want rehearse 0 "tag=v2.0.0${nl}todo=true" 'release: rehearsal of v2.0.0: nothing will be published'

new_repo
raw v2.0
plan --rehearse
want rehearse-bad-form 1 '' "$F1"

new_repo
lock_bump dev v2.0.1
plan --rehearse
want rehearse-lock-dev 1 '' "$F9"

new_repo
lock_bump v2.1.0 v2.0.1
plan --rehearse
want rehearse-lock-other-minor 1 '' 'release: console.lock pins v2.1.0, which does not share MAJOR.MINOR with v2.0.1'

# The harness: testlib.sh stops when mktemp fails, also in a caller without
# set -e, before any command can run on an empty T. rm and git are stubs
# that only log, so a broken testlib.sh cannot touch /repo even here.
h=$T/harness
mkdir -p "$h/release" "$h/bin"
cp "$SCRIPTS/testlib.sh" "$SCRIPTS/fixture.sh" "$h/release/"
# shellcheck disable=SC2016 # expanded by the script being written
printf '%s\n' '. "$(dirname -- "$0")/testlib.sh"' 'echo "T=[$T]"' new_repo 'echo reached' >"$h/release/caller.test.sh"
for tool in rm git; do
	# shellcheck disable=SC2016 # expanded by the script being written
	printf '#!/bin/sh\necho "%s $*" >>"$HARNESS_LOG"\n' "$tool" >"$h/bin/$tool"
	chmod +x "$h/bin/$tool"
done
cd "$h" || exit 1
if HARNESS_LOG=$h/log TMPDIR=$h/missing PATH="$h/bin:$PATH" sh "$h/release/caller.test.sh" >"$h/out" 2>/dev/null; then
	CODE=0
else
	CODE=$?
fi
OUT=$(cat "$h/out")
ERR=''
want harness-no-tmp 1 '' -
if [ -e "$h/log" ]; then bad harness-no-tmp-calls "$(cat "$h/log")"; else ok harness-no-tmp-calls; fi
cd "$T" || exit 1
rm -rf "${T:?}/harness"

# Usage.
cd "$T" || exit 1
plan --nope
want usage 2 '' "$USAGE"

finish
