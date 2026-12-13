#!/bin/sh
# docs-pages (M6c, R-DC7): builds the documentation site that GitHub Pages
# publishes, into OUT, which must be absent or empty.
#
#   GH_REPO=owner/name [DOCS_DEV_BRANCH=rebuild] [DOCS_TAG=vX.Y.Z] sh scripts/docs-pages.sh OUT
#
# OUT gets:
#   - <tag>/ for each promoted release (gh's release list: no draft, no
#     pre-release) whose tag is vMAJOR.MINOR.PATCH with an optional
#     pre-release and whose tree holds cmd/osdocs/main.go (v1's releases
#     have none), built from a worktree detached at refs/tags/<tag>;
#   - dev/, the head of origin/$DOCS_DEV_BRANCH (default rebuild), built
#     from a worktree too: in a run that Promoted calls, the checked-out
#     commit is the tag, not the branch;
#   - latest/, a copy of the release that GitHub calls Latest, when it was
#     built (until a v2 release is promoted, Latest is v1's, so none);
#   - index.html (the version list), 404.html and .nojekyll, written by
#     osdocs versions.
#
# Each version is built by its own tree's "osdocs build -mode pages", so a
# release's pages are those of its tag. With DOCS_TAG set (a run that
# Promoted calls with the promoted tag), the script fails unless that tag
# was built, so a promotion whose docs did not build turns the run red. It
# fails when either gh call fails, so a run never deploys a site that lacks
# releases without saying so. It reads releases and writes nothing but OUT
# and its own temporary worktrees, which it removes on exit.
#
# The script's own messages name a tag or a path inside OUT, never a host
# path. git's output is not shown (it names the temporary directory); what
# gh and go print is shown as it is.
set -eu

fail() {
	echo "docs-pages: $*" >&2
	exit 1
}

# TAG_RE is a release tag (R-DC7).
TAG_RE='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$'

is_tag() {
	printf '%s\n' "$1" | grep -Eq "$TAG_RE"
}

[ $# -eq 1 ] && [ -n "$1" ] || fail "usage: sh scripts/docs-pages.sh OUT"
[ -n "${GH_REPO:-}" ] || fail "GH_REPO is required (owner/name)"
DOCS_DEV_BRANCH=${DOCS_DEV_BRANCH:-rebuild}
DOCS_TAG=${DOCS_TAG:-}
if [ -n "$DOCS_TAG" ] && ! is_tag "$DOCS_TAG"; then
	fail "DOCS_TAG is not a release tag, vMAJOR.MINOR.PATCH"
fi

# OUT is made absolute before the script moves to the repository's root.
OUT=$1
case $OUT in
/*) ;;
*) OUT=$PWD/$OUT ;;
esac
cd "$(dirname "$0")/.."
git check-ref-format --branch "$DOCS_DEV_BRANCH" > /dev/null 2>&1 ||
	fail "DOCS_DEV_BRANCH is not a branch name"
command -v gh > /dev/null || fail "gh is needed"
command -v go > /dev/null || fail "go is needed"
mkdir -p "$OUT" 2> /dev/null || fail "OUT could not be created"
[ -z "$(ls -A "$OUT")" ] || fail "OUT is not empty: name a directory that is absent or empty"

# The worktrees are WORK/1, WORK/2, …; the trap removes each, then WORK.
WORK=
TREES=0
cleanup() {
	if [ -n "$WORK" ]; then
		i=1
		while [ "$i" -le "$TREES" ]; do
			git worktree remove --force "$WORK/$i" > /dev/null 2>&1 || true
			i=$((i + 1))
		done
		rm -rf "${WORK:?}"
		git worktree prune > /dev/null 2>&1 || true
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
WORK=$(mktemp -d 2> /dev/null) || fail "no temporary directory could be made"

# build LABEL REV builds the site of REV into OUT/LABEL, from a worktree.
build() {
	TREES=$((TREES + 1))
	tree=$WORK/$TREES
	git worktree add --quiet --detach "$tree" "$2" > /dev/null 2>&1 ||
		fail "$1: no worktree could be made"
	echo "docs-pages: building $1/"
	(cd "$tree" && go run ./cmd/osdocs build -mode pages -version "$1" -out "$OUT/$1") ||
		fail "$1: the site did not build"
}

# The promoted releases and Latest, read before anything is built.
RELEASES=$(gh api "repos/$GH_REPO/releases?per_page=100" --paginate \
	--jq '.[] | select(.draft or .prerelease | not) | .tag_name') ||
	fail "the release list could not be read"
LATEST=$(gh api "repos/$GH_REPO/releases/latest" --jq .tag_name) ||
	fail "the latest release could not be read"

# BUILT is " tag tag … ": the releases built, for the checks below.
BUILT=" "
set -f
for tag in $RELEASES; do
	if ! is_tag "$tag"; then
		echo "docs-pages: skipped a release whose tag is not vMAJOR.MINOR.PATCH"
		continue
	fi
	case $BUILT in *" $tag "*) continue ;; esac
	if ! git cat-file -e "refs/tags/$tag:cmd/osdocs/main.go" 2> /dev/null; then
		echo "docs-pages: skipped $tag: its tree has no cmd/osdocs"
		continue
	fi
	build "$tag" "refs/tags/$tag"
	BUILT="$BUILT$tag "
done
set +f

build dev "origin/$DOCS_DEV_BRANCH"

case $BUILT in
*" $LATEST "*)
	cp -R "$OUT/$LATEST" "$OUT/latest"
	echo "docs-pages: latest/ is $LATEST/"
	;;
*) echo "docs-pages: no latest/: the latest release was not built" ;;
esac

if [ -n "$DOCS_TAG" ]; then
	case $BUILT in
	*" $DOCS_TAG "*) [ -f "$OUT/$DOCS_TAG/index.html" ] || fail "$DOCS_TAG/ has no index.html" ;;
	*) fail "$DOCS_TAG was not built: it is not a promoted release with cmd/osdocs" ;;
	esac
fi

go run ./cmd/osdocs versions -root "$OUT"
