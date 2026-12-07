#!/bin/sh
# docs-offline (M6c, Task 8): proves that the documentation site builds with
# no network, from nothing but Go and the module cache.
#
#   sh scripts/docs-offline.sh
#
# It fills the module cache on the host (go mod download, the one step that
# may use the network), then builds the site in a container that has no
# network at all: golang:<go.mod's Go>-bookworm (osv2-docs-offline-<pid>,
# --rm, --network none, as the calling user), with the repository and the
# module cache mounted read-only, GOPROXY=off and
# GOFLAGS="-mod=readonly -buildvcs=false". Nothing can be fetched or
# rewritten, and -buildvcs=false is there because the read-only mount has no
# usable git. The build is "go run ./cmd/osdocs build": the sources and the
# code that the server serves under /docs.
#
# The container is stopped on an interrupt. Messages name the step, never a
# host path.
set -eu

fail() {
	echo "docs-offline: $*" >&2
	exit 1
}

cd "$(dirname "$0")/.."
command -v go > /dev/null || fail "go is needed"
command -v docker > /dev/null || fail "docker is needed"

GO_VERSION=$(awk '$1 == "go" { print $2; exit }' go.mod)
[ -n "$GO_VERSION" ] || fail "go.mod names no Go version"
IMAGE="golang:$GO_VERSION-bookworm"

go mod download || fail "go mod download failed"
MODCACHE=$(go env GOMODCACHE)
[ -d "$MODCACHE" ] || fail "there is no module cache after go mod download"

RUNNING=
cleanup() {
	if [ -n "$RUNNING" ]; then
		docker stop "$RUNNING" > /dev/null 2>&1 || true
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "docs-offline: building the site in $IMAGE with no network"
RUNNING="osv2-docs-offline-$$"
# In the background with a wait, so an INT or TERM runs the trap at once.
docker run --rm --name "$RUNNING" --network none --user "$(id -u):$(id -g)" \
	-e GOPROXY=off -e GOFLAGS="-mod=readonly -buildvcs=false" -e GOCACHE=/tmp/gocache \
	-v "$PWD":/src:ro -v "$MODCACHE":/go/pkg/mod:ro -w /src "$IMAGE" \
	sh -c 'go run ./cmd/osdocs build -out /tmp/site && test -f /tmp/site/index.html' &
if ! wait $!; then
	RUNNING=
	fail "the site did not build with no network"
fi
RUNNING=
echo "docs-offline: the site builds with no network"
