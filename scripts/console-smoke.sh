#!/bin/sh
# console-smoke (M6b, Task 21): the console's Playwright suite against a
# fresh in-process server (internal/e2e TestConsoleSmoke), in embedded mode.
#
#   sh scripts/console-smoke.sh CONSOLE_DIR
#
# CONSOLE_DIR is a checkout (or worktree) of the console at the version
# internal/console/console.lock pins (CI checks out that tag); it is never
# written to. While internal/console/console.lock is not a release, the
# checkout's site/ is built from a copy, in node:<.nvmrc>-bookworm
# (osv2-console-build-<pid>, --rm, as the calling user), and the test serves
# it (OS_CONSOLE_SMOKE_SITE); with a release lock the embedded site is
# served. The test then copies the checkout again and runs npm ci and
# playwright test in the pinned Playwright image (osv2-console-smoke-<pid>).
#
# Every container is stopped on an interrupt. Messages name the step, never
# a host path or a secret.
set -eu

fail() {
	echo "console-smoke: $*" >&2
	exit 1
}

[ $# -eq 1 ] && [ -n "$1" ] || fail "usage: make console-smoke CONSOLE_DIR=<console checkout at the lock's version>"
[ -f "$1/package.json" ] && [ -d "$1/e2e" ] || fail "CONSOLE_DIR is not a console checkout (no package.json or e2e/)"
CONSOLE_DIR=$(cd "$1" && pwd)
cd "$(dirname "$0")/.."
command -v docker > /dev/null || fail "docker is needed"

WORK=
RUNNING=
cleanup() {
	if [ -n "$RUNNING" ]; then
		docker stop "$RUNNING" > /dev/null 2>&1 || true
	fi
	if [ -n "$WORK" ]; then
		rm -rf "$WORK"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

VERSION=$(awk '$1 == "version" { print $2; exit }' internal/console/console.lock)
# A release is osconsolesync's finalRE, as in ci.yml: an rc lock is not one.
KIND=build
if printf '%s\n' "$VERSION" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'; then
	KIND=release
fi
case "$KIND" in
release)
	echo "console-smoke: console.lock is release $VERSION: the embedded site is served"
	unset OS_CONSOLE_SMOKE_SITE
	;;
*)
	[ -f "$CONSOLE_DIR/.nvmrc" ] || fail "the checkout has no .nvmrc"
	NODE_IMAGE="node:$(tr -d '[:space:]' < "$CONSOLE_DIR/.nvmrc")-bookworm"
	WORK=$(mktemp -d "${TMPDIR:-/tmp}/osv2-console-smoke-XXXXXX")
	mkdir "$WORK/console"
	# The checkout without what a build, npm ci or a run makes.
	tar -C "$CONSOLE_DIR" --exclude=./node_modules --exclude=./.git --exclude=./.e2e-bin \
		--exclude=./site --exclude=./test-results --exclude=./playwright-report -cf - . |
		tar -C "$WORK/console" -xf -
	mkdir "$WORK/console/site"
	echo "console-smoke: console.lock is not a release: building the checkout's site/ in $NODE_IMAGE"
	RUNNING="osv2-console-build-$$"
	# In the background with a wait, so an INT or TERM runs the trap at once.
	docker run --rm --name "$RUNNING" --user "$(id -u):$(id -g)" -e HOME=/tmp \
		-v "$WORK/console":/w -w /w "$NODE_IMAGE" \
		sh -c 'npm ci --ignore-scripts && npm run build' > "$WORK/build.log" 2>&1 &
	if ! wait $!; then
		RUNNING=
		tail -n 40 "$WORK/build.log" >&2
		fail "the site build failed"
	fi
	RUNNING=
	[ -f "$WORK/console/site/index.html" ] || fail "the site build wrote no site/index.html"
	export OS_CONSOLE_SMOKE_SITE="$WORK/console/site"
	;;
esac

export OS_CONSOLE_SMOKE="$CONSOLE_DIR"
# In the foreground: the test stops its own container
# (osv2-console-smoke-<pid>) at its end, on its timeout, and on an INT or
# TERM, which it catches while the suite runs.
go test -count=1 -timeout=30m -run '^TestConsoleSmoke$' -v ./internal/e2e/
