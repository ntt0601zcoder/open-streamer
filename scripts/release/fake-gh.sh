#!/bin/sh
# scripts/release/fake-gh.sh: the release tests' stand-in for gh, installed
# by the tests as "gh" first on PATH. It answers only the argument lists of
# lib.sh's gh reads, the draft deletion and "release create"; it never runs
# another program named gh and never reaches the network. The same file in
# the server and the console (shared.sha256): change it in the console first.
#
# Its state is files in $FAKE_GH; it answers only for "repos/$GH_REPO/...":
#   tip           the head of release; missing: HTTP 404
#   tag-<V>       "<type> <sha>"; missing: HTTP 404
#   tags          the matching-refs lines ("refs/tags/v1.0.0"); missing: none;
#                 the one line "404": HTTP 404
#   releases      the gh_releases lines; missing: none; the one line "404":
#                 HTTP 404
#   after         what gh_release prints; missing: HTTP 404
#   latest        what gh_latest prints: the k-th read prints line k, the
#                 last line repeats (the count is kept in latest-reads), and
#                 a line "404" answers HTTP 404; missing: HTTP 404
#   break         when present, every read fails: "gh: <text> (HTTP <its
#                 content>)" on stderr, exit 1
#   calls         every write is appended here, one line: "DELETE <id>" or
#                 "CREATE <the arguments after 'release create'>"
#   create-tag    "release create" writes this content as tag-<V> instead of
#                 "commit <the --target value>": GitHub ignoring --target
#                 because the tag already existed
#   create-fails  "release create" fails: "gh: SECRET-LOOKING-TEXT (HTTP <its
#                 content>)", or "gh: SECRET-LOOKING-TEXT" when it is empty
#   delete-fails  the deletion fails: "gh: <text> (HTTP <its content>)"
# A 404 is exit 1 with "gh: Not Found (HTTP 404)" on stderr. The failures'
# <text> holds $GH_TOKEN, so a test sees it if gh's stderr is ever printed.
# An argument list it does not know is exit 97, "fake-gh: unexpected call".
set -eu

unexpected() {
	echo 'fake-gh: unexpected call' >&2
	exit 97
}

not_found() {
	echo 'gh: Not Found (HTTP 404)' >&2
	exit 1
}

# failed FILE: exit 1 with FILE's content as the HTTP status.
failed() {
	printf 'gh: request with token %s failed (HTTP %s)\n' "${GH_TOKEN-}" "$(cat "$FAKE_GH/$1")" >&2
	exit 1
}

# answer NAME: the read of state file NAME; HTTP 404 when it is missing.
answer() {
	if [ -f "$FAKE_GH/break" ]; then
		failed break
	fi
	if [ ! -f "$FAKE_GH/$1" ]; then
		not_found
	fi
	cat "$FAKE_GH/$1"
}

# list NAME: the read of state file NAME; nothing when it is missing, and
# HTTP 404 when it is the one line "404".
list() {
	if [ -f "$FAKE_GH/break" ]; then
		failed break
	fi
	if [ -f "$FAKE_GH/$1" ]; then
		if [ "$(cat "$FAKE_GH/$1")" = 404 ]; then
			not_found
		fi
		cat "$FAKE_GH/$1"
	fi
}

latest() {
	if [ -f "$FAKE_GH/break" ]; then
		failed break
	fi
	n=0
	if [ -f "$FAKE_GH/latest-reads" ]; then
		n=$(cat "$FAKE_GH/latest-reads")
	fi
	n=$((n + 1))
	echo "$n" >"$FAKE_GH/latest-reads"
	if [ ! -f "$FAKE_GH/latest" ]; then
		not_found
	fi
	line=$(awk -v n="$n" '{ last = $0 } NR == n { print; found = 1; exit } END { if (!found) print last }' "$FAKE_GH/latest")
	if [ "$line" = 404 ]; then
		not_found
	fi
	printf '%s\n' "$line"
}

# a_tag V: status 0 when V can name a state file.
a_tag() {
	case $1 in
	'' | *[!v0-9.]*) return 1 ;;
	esac
}

: "${FAKE_GH:?}"
[ -n "${GH_REPO-}" ] || unexpected
r="repos/$GH_REPO"
jq_tag='.object.type + " " + .object.sha'
jq_releases='.[] | "\(.id) \(.draft) \(.prerelease) \(.tag_name)"'
jq_release='"\(.draft) \(.prerelease) \(.assets | length)"'

if [ "$#" -eq 4 ] && [ "$1" = api ] && [ "$3" = --jq ]; then
	path=$2
	jq=$4
	if [ "$path" = "$r/git/ref/heads/release" ] && [ "$jq" = .object.sha ]; then
		answer tip
		exit 0
	fi
	if [ "$path" = "$r/releases/latest" ] && [ "$jq" = .tag_name ]; then
		latest
		exit 0
	fi
	case $path in
	"$r/git/ref/tags/"*)
		v=${path#"$r/git/ref/tags/"}
		if a_tag "$v" && [ "$jq" = "$jq_tag" ]; then
			answer "tag-$v"
			exit 0
		fi
		;;
	"$r/releases/tags/"*)
		v=${path#"$r/releases/tags/"}
		if a_tag "$v" && [ "$jq" = "$jq_release" ]; then
			answer after
			exit 0
		fi
		;;
	esac
	unexpected
fi

if [ "$#" -eq 5 ] && [ "$1" = api ] && [ "$2" = --paginate ] && [ "$4" = --jq ]; then
	if [ "$3" = "$r/git/matching-refs/tags/v" ] && [ "$5" = '.[].ref' ]; then
		list tags
		exit 0
	fi
	if [ "$3" = "$r/releases?per_page=100" ] && [ "$5" = "$jq_releases" ]; then
		list releases
		exit 0
	fi
	unexpected
fi

if [ "$#" -eq 4 ] && [ "$1" = api ] && [ "$2" = -X ] && [ "$3" = DELETE ]; then
	case $4 in
	"$r/releases/"*)
		id=${4#"$r/releases/"}
		case $id in
		'' | *[!0-9]*) unexpected ;;
		esac
		echo "DELETE $id" >>"$FAKE_GH/calls"
		if [ -f "$FAKE_GH/delete-fails" ]; then
			failed delete-fails
		fi
		exit 0
		;;
	esac
	unexpected
fi

if [ "$#" -ge 3 ] && [ "$1" = release ] && [ "$2" = create ]; then
	shift 2
	echo "CREATE $*" >>"$FAKE_GH/calls"
	v=$1
	a_tag "$v" || unexpected
	target=''
	prev=''
	for a in "$@"; do
		if [ "$prev" = --target ]; then
			target=$a
		fi
		prev=$a
	done
	if [ -f "$FAKE_GH/create-fails" ]; then
		status=$(cat "$FAKE_GH/create-fails")
		if [ -n "$status" ]; then
			echo "gh: SECRET-LOOKING-TEXT (HTTP $status)" >&2
		else
			echo 'gh: SECRET-LOOKING-TEXT' >&2
		fi
		exit 1
	fi
	if [ -f "$FAKE_GH/create-tag" ]; then
		cat "$FAKE_GH/create-tag" >"$FAKE_GH/tag-$v"
	else
		echo "commit $target" >"$FAKE_GH/tag-$v"
	fi
	echo "https://github.invalid/$GH_REPO/releases/tag/$v"
	exit 0
fi

unexpected
