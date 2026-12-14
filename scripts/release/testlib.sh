# scripts/release/testlib.sh: the harness of the release scripts' tests.
# Sourced by every scripts/release/*.test.sh, which is run as
# `sh scripts/release/NAME.test.sh`; it finds this directory through $0.
# The same file in the server and the console (shared.sha256).
#
#   T                   a fresh temporary directory, removed on exit
#   SCRIPTS             the absolute path of scripts/release
#   ok NAME; bad NAME [DETAIL]; finish
#                       as scripts/pack.test.sh; finish exits 1 when bad ran
#   new_repo            T/repo: branch main with one commit holding fixture
#                       v2.0.0, tags v1.0.0 and v1.1.0 on it, branch release
#                       at that commit; cwd = T/repo on main
#   bump V              fixture V, committed on main
#   raw TEXT            the version source holding TEXT as it is, committed
#                       on main
#   merge_main          checks out release and merges main with --no-ff: the
#                       Merge button's shape
#   plan ARGS...        runs plan.sh ARGS in the current directory, with
#                       RELEASE_MAIN_REF defaulting to main; sets CODE, OUT,
#                       ERR
#   want NAME CODE OUT ERR
#                       ok when all three equal the arguments; "-" leaves one
#                       unchecked
#   env_set NAME VALUE  sets NAME to VALUE and exports it
#   env_clear NAME...   unsets each NAME
#
# fixture V and fixture_raw TEXT come from this repository's fixture.sh.
#
# Rule: never put an assignment in front of a function call (VAR=x plan,
# LOCK=dev bump). POSIX leaves unspecified whether it outlives the call:
# dash drops it, bash 3.2 --posix (macOS's /bin/sh) keeps it, and the value
# then leaks into every later row. Use env_set, the call, then env_clear.
# In front of a command that is not a function (VAR=x sh ...) it is fine.

SCRIPTS=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd) || exit 1
# T is never empty, whatever the caller's options: without set -e an empty
# T would turn "$T/repo" into /repo.
T=$(mktemp -d) || exit 1
if [ -z "$T" ] || [ ! -d "$T" ]; then
	exit 1
fi
trap 'cd / && rm -rf "${T:?}"' EXIT
trap 'exit 1' HUP INT TERM
failures=0

# Git reads no configuration but the repository's own, and the release
# scripts see none of the variables a workflow would give them.
GIT_CONFIG_GLOBAL=/dev/null
GIT_CONFIG_SYSTEM=/dev/null
export GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_NAMESPACE
unset RELEASE_MAIN_REF RELEASE_PR_HEAD_REF RELEASE_PR_HEAD_REPO GITHUB_REPOSITORY
unset RELEASE_TODO RELEASE_DRY_RUN TAG GITHUB_SHA GH_REPO GH_TOKEN GITHUB_TOKEN

. "$SCRIPTS/fixture.sh"

ok() { echo "ok   $*"; }
bad() {
	echo "FAIL $*" >&2
	failures=$((failures + 1))
}
finish() {
	if [ "$failures" -ne 0 ]; then
		echo "$(basename -- "$0"): $failures failed" >&2
		exit 1
	fi
	echo "$(basename -- "$0"): all passed"
}

new_repo() {
	cd "$T" || exit 1
	rm -rf "${T:?}/repo"
	git init -q -b main "$T/repo"
	cd "$T/repo" || exit 1
	git config user.name test
	git config user.email test@example.invalid
	git config commit.gpgsign false
	git config tag.gpgsign false
	fixture v2.0.0
	git add -A
	git commit -q -m first
	git tag v1.0.0
	git tag v1.1.0
	git branch release
}

bump() {
	git checkout -q main
	fixture "$1"
	git add -A
	git commit -q -m "bump $1"
}

raw() {
	git checkout -q main
	fixture_raw "$1"
	git add -A
	git commit -q -m raw
}

merge_main() {
	git checkout -q release
	git merge -q --no-ff --no-edit main
}

plan() {
	if RELEASE_MAIN_REF=${RELEASE_MAIN_REF:-main} sh "$SCRIPTS/plan.sh" "$@" >"$T/plan.out" 2>"$T/plan.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/plan.out")
	ERR=$(cat "$T/plan.err")
}

env_set() {
	export "$1=$2"
}

env_clear() {
	unset "$@"
}

want() {
	if { [ "$2" = - ] || [ "$CODE" = "$2" ]; } &&
		{ [ "$3" = - ] || [ "$OUT" = "$3" ]; } &&
		{ [ "$4" = - ] || [ "$ERR" = "$4" ]; }; then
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
