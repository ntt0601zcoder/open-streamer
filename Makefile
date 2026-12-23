.PHONY: test test-shard test-release test-gosrt test-pinned lint tools fmt tidy vet check cover covercheck fixtures test-ci-peers ostranscoder test-transcode test-nvenc openstreamer build docs docs-gen docs-serve docs-offline console-sync console-dev console-check console-smoke

# The whole suite in one go. -timeout is for each package: internal/e2e alone
# takes about 19 min on a CI runner's 4 cores, so 40m holds on a slow host.
test:
	go test -race -shuffle=on -count=1 -timeout=40m ./...

# One shard of the suite, as CI's job test-shard runs it (cmd/osci), for a
# failure of that job: SHARD=e2e-2-of-4 is part 2 of the 4 parts of
# internal/e2e's tests, SHARD=soak-1-of-1 is internal/soak and the packages
# below it, and SHARD=packages-1-of-2 is part 1 of the 2 parts of every other
# package. The coverage profile goes to PROFILE,
# coverage-$(SHARD).out by default.
test-shard: export OSCI_SHARD := $(value SHARD)
test-shard: export OSCI_PROFILE := $(if $(value PROFILE),$(value PROFILE),coverage-$(value SHARD).out)
test-shard:
	@test -n "$$OSCI_SHARD" || { echo 'usage: make test-shard SHARD=packages-I-of-N|soak-I-of-N|e2e-I-of-N [PROFILE=FILE]' >&2; exit 2; }
	go run ./cmd/osci test "$$OSCI_SHARD" "$$OSCI_PROFILE"

# The release scripts' tests (scripts/release/*.test.sh) and those of the bundled libraries' notices and
# encoders (scripts/ffmpeg-notices.test.sh), which make test also runs through internal/release.
test-release:
	@for t in scripts/release/*.test.sh scripts/ffmpeg-notices.test.sh; do sh "$$t" || exit 1; done

# test-gosrt runs the tests of the vendored gosrt (third_party/gosrt, its own
# module, which ./... does not reach). It runs without -race: upstream's
# TestEncryptionRetransmit races on its own onSend hook (see the directory's
# README.open-streamer). CI runs it as its own step, so make test leaves it
# out and make check takes it.
test-gosrt:
	cd third_party/gosrt && go test -count=1 ./...

# test-pinned is make test under go.mod's Go, the version CI installs: run it
# before pushing when the host's Go is newer.
GO_PINNED := $(shell awk '$$1 == "go" { print $$2; exit }' go.mod)
test-pinned:
	GOTOOLCHAIN=go$(GO_PINNED) go test -race -shuffle=on -count=1 -timeout=40m ./...

lint:
	golangci-lint run ./...

tools:
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0

# fmt leaves third_party alone: it holds upstream code as published. docs is
# a Go package too (docs.go and the tests that check the pages).
fmt:
	@if command -v gofumpt >/dev/null 2>&1; then gofumpt -l -w cmd internal pkg docs; else gofmt -l -w cmd internal pkg docs; fi

tidy:
	go mod tidy

vet:
	go vet ./...

check: tidy vet lint test test-gosrt

cover:
	go test -race -shuffle=on -count=1 -timeout=40m -coverprofile=coverage.out ./...

covercheck:
	go run github.com/vladopajic/go-test-coverage/v2@v2.22.0 -c .testcoverage.yml

fixtures:
	sh testdata/fixtures/gen.sh

# The server, pure Go, at bin/openstreamer. A development build prints
# VERSION's content, "-dev+", the commit, and ".dirty" when the tree differs;
# "unknown" instead of the commit outside a git checkout of this repository
# (a tarball). Only the release workflow stamps the bare version.
openstreamer:
	@v=$$(cat VERSION) || exit 1; \
	c=unknown; \
	if [ "$$(git rev-parse --show-toplevel 2>/dev/null)" = "$(CURDIR)" ]; then \
		c=$$(git rev-parse --short=12 HEAD 2>/dev/null) || c=unknown; \
	fi; \
	if [ "$$c" != unknown ] && ! git diff --quiet HEAD; then c=$$c.dirty; fi; \
	go build -ldflags "-X main.version=$$v-dev+$$c" -o bin/openstreamer ./cmd/openstreamer

# build is the server and nothing else: it needs Go and the module cache, no
# other toolchain. The documentation is Markdown embedded by package docs
# and built by the server itself on the first request to /docs, so no site
# is built here; neither is the transcoder (make ostranscoder).
build: openstreamer

# The documentation site (M6c; cmd/osdocs, internal/docsite). The sources
# are the Markdown pages under docs/, and every target here is Go alone.
#
# docs writes the site to dist/docs as GitHub Pages publishes one version
# (pages mode, the version dev). It replaces the directory.
docs:
	rm -rf dist/docs
	go run ./cmd/osdocs build -out dist/docs

# docs-gen writes the one generated page, docs/reference/api.md, from
# internal/api/openapi.json. Run it after an edit of that document and
# commit the page: TestAPIReferenceUpToDate (package docs) fails otherwise.
docs-gen:
	go run ./cmd/osdocs gen

# docs-serve previews the pages under docs/ at http://127.0.0.1:8099/docs/,
# with the server's headers. Every request builds the sources again, so an
# edit shows on a reload, and a page that breaks the build is named on
# stderr. For another address: go run ./cmd/osdocs serve -listen ADDR -src docs.
docs-serve:
	go run ./cmd/osdocs serve -src docs

# docs-offline proves the site builds with no network: after go mod
# download, osdocs build runs in golang:<go.mod's Go>-bookworm with
# --network none (osv2-docs-offline-<pid>). See scripts/docs-offline.sh.
docs-offline:
	@sh scripts/docs-offline.sh

# The embedded console (internal/console, R-CN2). The build itself never
# fetches it: site/ and console.lock are committed, and these targets are
# the only ones that touch the network or another checkout.
#
# console-sync pins a release: it downloads the tarball of VERSION, checks it
# against SHA256 (copied from the release's SHA256SUMS), then replaces
# internal/console/site/ and console.lock. Commit both.
# The values reach the shell through the environment, never pasted into the
# command line, so no quote or $ in them is interpreted.
console-sync: export OSC_VERSION := $(value VERSION)
console-sync: export OSC_SHA256 := $(value SHA256)
console-sync:
	@test -n "$$OSC_VERSION" && test -n "$$OSC_SHA256" || { echo 'usage: make console-sync VERSION=vMAJOR.MINOR.PATCH SHA256=<hex from the release SHA256SUMS>' >&2; exit 2; }
	go run ./cmd/osconsolesync -version "$$OSC_VERSION" -sha256 "$$OSC_SHA256"

# console-dev installs CONSOLE_DIR/site/, built there first (npm run build in
# the console checkout), as version dev, to try an unreleased console in the
# server. Never commit a dev lock: CI's console-embed job refuses it
# (-require-release).
console-dev: export OSC_CONSOLE_DIR := $(value CONSOLE_DIR)
console-dev:
	@test -n "$$OSC_CONSOLE_DIR" || { echo 'usage: make console-dev CONSOLE_DIR=<console checkout with site/ built>' >&2; exit 2; }
	go run ./cmd/osconsolesync -from-dir "$$OSC_CONSOLE_DIR"

# console-check proves site/ matches console.lock and, for a release lock,
# that the release tarball matches both (it downloads it).
console-check:
	go run ./cmd/osconsolesync -check

# console-smoke runs the console's Playwright suite against a fresh
# in-process server (TestConsoleSmoke, embedded mode) in the pinned
# Playwright image. CONSOLE_DIR is a checkout of the console at the version
# console.lock pins, never written to. With a release lock the embedded site
# is served and nothing is built; with a lock that is not a release, the
# checkout's site/ is built first from a copy, in node:<.nvmrc>-bookworm
# (osv2-console-build-<pid>). See
# scripts/console-smoke.sh. CONSOLE_DIR defaults to ../open-streamer-console
# here only: console-dev keeps requiring it.
console-smoke: export OSC_CONSOLE_DIR := $(if $(value CONSOLE_DIR),$(value CONSOLE_DIR),../open-streamer-console)
console-smoke:
	@sh scripts/console-smoke.sh "$$OSC_CONSOLE_DIR"

# The packages whose tests use ffmpeg, ffprobe, VLC or GStreamer, run in a
# throwaway container of testdata/peers/Dockerfile.ci (CI's Ubuntu 24.04
# peers: ffmpeg 6.1, VLC 3, GStreamer 1.24). See scripts/test-ci-peers.sh;
# ARGS takes go test flags and packages, split on spaces and passed as
# written: $(value ARGS) keeps make from expanding the $ of a pattern (it
# read "$ " as a variable and swallowed the package after it), and the
# shell neither globs nor interprets | or ; in it. Quotes are not removed,
# so write no inner quotes: ARGS='-run ^TestX$ ./pkg/rtsp/'.
test-ci-peers: export TEST_CI_PEERS_ARGS := $(value ARGS)
test-ci-peers:
	@set -f; sh scripts/test-ci-peers.sh $$TEST_CI_PEERS_ARGS

# The transcoder (M4a). Both targets fetch the pinned FFmpeg 8.1 on the host
# first (scripts/ffmpeg-dev.sh, cached in ~/.cache/osv2-ffmpeg), then run in
# osv2-ci-peers:m4a through scripts/test-ci-peers.sh --exec, with its mounts:
# Ubuntu 24.04's glibc, and PKG_CONFIG_PATH and LD_LIBRARY_PATH on the
# prefix. The arch is the host's: there is no cross build.
OSTX_ARCH := $(shell uname -m | sed 's/^x86_64$$/amd64/; s/^aarch64$$/arm64/')

# Builds and bundles cmd/ostranscoder into dist/ostranscoder-<arch>/: the
# binary, with DT_RPATH $$ORIGIN/lib, and lib/ with the FFmpeg libraries it
# links. See scripts/bundle-ostranscoder.sh.
ostranscoder:
	@sh scripts/ffmpeg-dev.sh $(OSTX_ARCH) >/dev/null
	@sh scripts/test-ci-peers.sh --name osv2-ostx-build-$$$$ --exec \
		sh scripts/bundle-ostranscoder.sh $(OSTX_ARCH) dist/ostranscoder-$(OSTX_ARCH)

# go test -race -tags libav $(ARGS) in the same container. ARGS is quoted as
# for test-ci-peers, and defaults to the cgo packages that exist.
TRANSCODE_PKGS := $(patsubst %,./%/...,$(wildcard internal/transcode/native cmd/ostranscoder))
test-transcode: export TEST_TRANSCODE_ARGS := $(value ARGS)
test-transcode:
	@sh scripts/ffmpeg-dev.sh $(OSTX_ARCH) >/dev/null
	@set -f; sh scripts/test-ci-peers.sh --name osv2-ostx-test-$$$$ --exec \
		go test -race -tags libav $${TEST_TRANSCODE_ARGS:-$(TRANSCODE_PKGS)}

# The GPU proof (ruling R-C12), on this host only: refuses to start while
# another process holds NVENC sessions or GPU compute (OS_NVENC_SHARED=1
# warns instead), runs the NVENC scenarios on the host against the bundle
# with OS_NVENC=1 and OS_REQUIRE_NVENC=1 (the device tests are opt-in: a
# plain make test opens no NVENC session), plays the recorded presentation in VLC in
# osv2-ci-peers:m4a, and writes dist/nvenc-report/report.md. See
# scripts/test-nvenc.sh.
test-nvenc:
	@sh scripts/test-nvenc.sh
