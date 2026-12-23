#!/usr/bin/env bash
# The licence notices of the libraries linked into the pinned FFmpeg
# (scripts/ffmpeg-dev.sh). The archive holds FFmpeg's own licence alone, so
# third_party/ffmpeg-notices/ holds, per target (linux64 for amd64,
# linuxarm64 for arm64), the list of what FFmpeg-Builds' recipe builds into
# it, and one folder of notices per library:
#
#   <target>.list
#     # asset <the archive's name>
#     # sha256 <the sha256 ffmpeg-dev.sh pins for it>
#     # recipe <the recipe's repository> <its commit>
#     # derived <the digest of these three and of every entry's name, flag,
#               source and commit, as derive prints them>
#     encoders: <the software encoders the transcoder uses>
#     <name> <spdx> <flag|-> <source> <commit|tag|revision|sha256>
#       name: the recipe script's, without its number; <name>-2 is its
#         second source. spdx: an SPDX expression, spaces included.
#         flag: FFmpeg's configure flags that name it, comma-joined.
#   TOOLS          how the notices were made, crates included
#   <name>/
#     SOURCE       lines "source URL", "commit COMMIT", "licence SPDX",
#                  "file <file here> <path in the source>", and one
#                  "component <path> <origin> <spdx>" per vendored component
#                  or crate, or "components: none"; a "#" line is a remark
#     LICENSE*, COPYING*, ...  the library's own files, unmodified
#     THIRD-PARTY  per component, the line "=== <path> <origin> <spdx>",
#                  exactly as SOURCE has it, then its licence text
#
# derive prints a draft list: every source the recipe builds for that
# target and variant, build-only ones included. Its licences are
# NOASSERTION and its encoders: line is empty, for a person to fill in. It
# RUNS the recipe's scripts (as the recipe's own generate.sh does) from a
# clone of the release's tag, or from --recipe DIR. Run it only when the
# FFmpeg archive changes.
# derive --verify derives again and fails when the names, flags, sources or
# commits differ from LIST. The licences and the encoders are not compared.
# It ends with the list's "# derived" line when that alone is wrong.
# check is offline. It fails, after reporting every problem, unless the
# list is of the pinned archive, its "# derived" digest is its own, so that
# no entry was dropped or changed since derive printed the list (most
# libraries have no flag, and nothing else would miss them), each --enable-
# flag of the configure line inside the archive's libavutil names an entry,
# each entry has its notice,
# and the Rust code that left its path in the libraries is a component: the
# standard library as "component rust-std <repository>@<rustc's commit>
# <spdx>", a crate as "component [<folder>/]crate:<name>@<version> ...". It
# runs no binary of the archive, so it judges any architecture.
# copy puts the list and its libraries' folders into OUTDIR.
#
# stderr: "ffmpeg-notices: ..."; no message holds a host path
# exit:   1 refused; 2 usage
set -euo pipefail
export LC_ALL=C

usage='usage: scripts/ffmpeg-notices.sh derive [--recipe DIR] <amd64|arm64>
       scripts/ffmpeg-notices.sh derive --verify [--recipe DIR] <amd64|arm64> <list>
       scripts/ffmpeg-notices.sh check <amd64|arm64> <prefix> <notices-dir>
       scripts/ffmpeg-notices.sh copy <amd64|arm64> <notices-dir> <outdir>'
recipe_url=https://github.com/FFmpeg-Builds/FFmpeg-Builds

usage() {
	echo "$usage" >&2
	exit 2
}

note() { echo "ffmpeg-notices: $*" >&2; }

die() {
	note "$*"
	exit 1
}

# problem reports one failure and goes on, so that one run names them all.
problems=0
problem() {
	note "$*"
	problems=$((problems + 1))
}

# set_arch ARCH: target, and the archive scripts/ffmpeg-dev.sh pins for it:
# asset, sum and release. The pins are read, not run.
set_arch() {
	arch=$1
	case $arch in
	amd64) target=linux64 ;;
	arm64) target=linuxarm64 ;;
	*) usage ;;
	esac
	list=$target.list
	local pins
	pins=$(awk -v arch="$arch" '
		$1 == arch ")" { on = 1 }
		on && $1 == ";;" { on = 0 }
		/^release=/ { print }
		on && $1 ~ /^(asset|sum)=/ { print $1 }
	' "$here/ffmpeg-dev.sh" 2>/dev/null) || pins=''
	asset=$(sed -n 's/^asset=//p' <<<"$pins")
	sum=$(sed -n 's/^sum=//p' <<<"$pins")
	release=$(sed -n 's/^release=//p' <<<"$pins")
	[[ -n $asset && $sum =~ ^[0-9a-f]{64}$ && -n $release ]] ||
		die "scripts/ffmpeg-dev.sh does not pin an archive for $arch"
	[[ $asset =~ ^ffmpeg-.+-${target}-([a-z-]+)-([0-9.]+)\.tar\.xz$ ]] ||
		die "the asset of $arch is not named ffmpeg-<version>-$target-<variant>-<FFmpeg's branch>.tar.xz"
	variant=${BASH_REMATCH[1]}
	branch=${BASH_REMATCH[2]}
}

# is_switch FLAG: a flag of FFmpeg's configure that names no library.
is_switch() {
	case $1 in
	--enable-gpl | --enable-version3 | --enable-shared | --enable-static | --enable-pic | --enable-cuda-llvm) return 0 ;;
	esac
	return 1
}

# read_list FILE: the entries of a list of this archive: names, in its
# order, and spdx, flag, source and commit by name; recipe, its recipe's
# commit, derived, the digest it states, and has_encoders and encoders. A
# list of another archive, or one that cannot be read whole, is refused.
read_list() {
	local file=$1 line n=0 malformed=0 list_asset='' list_sum=''
	names=()
	recipe=''
	derived=''
	encoders=''
	has_encoders=0
	declare -gA spdx=() flag=() source=() commit=()
	[ -f "$file" ] && [ -r "$file" ] || die "$list is missing"
	# The licence may hold spaces; the other fields do not.
	local entry='^([a-z0-9][a-z0-9._+-]*) ([^ ].*[^ ]|[^ ]) (-|--enable-[a-z0-9_-]+(,--enable-[a-z0-9_-]+)*) ([a-z]+://[^ ]+) ([^ ]+)$'
	while IFS= read -r line || [ -n "$line" ]; do
		n=$((n + 1))
		case $line in
		'# asset '*) list_asset=${line#'# asset '} ;;
		'# sha256 '*) list_sum=${line#'# sha256 '} ;;
		'# recipe '*) recipe=${line##* } ;;
		'# derived '*) derived=${line#'# derived '} ;;
		'' | '#'*) ;;
		encoders:*)
			has_encoders=1
			encoders=$(xargs <<<"${line#encoders:}")
			;;
		*)
			if [[ $line =~ $entry ]]; then
				local name=${BASH_REMATCH[1]}
				if [ -n "${spdx[$name]+x}" ]; then
					note "$list names $name twice"
					malformed=1
					continue
				fi
				names+=("$name")
				spdx[$name]=${BASH_REMATCH[2]}
				flag[$name]=${BASH_REMATCH[3]}
				source[$name]=${BASH_REMATCH[5]}
				commit[$name]=${BASH_REMATCH[6]}
			else
				note "$list line $n is not \"<name> <spdx> <flag|-> <source> <commit>\""
				malformed=1
			fi
			;;
		esac
	done <"$file"
	[ "$list_sum" = "$sum" ] && [ "$list_asset" = "$asset" ] ||
		die "$list was derived from another archive; run scripts/ffmpeg-notices.sh derive $arch"
	[ "$malformed" = 0 ] || exit 1
	[ "${#names[@]}" -gt 0 ] || die "$list names no library"
}

# digest RECIPE-COMMIT: the digest of the pinned archive, of the recipe's
# commit and of the entries on stdin, "<name> <flag|-> <source> <commit>"
# each, in any order. The licences and the encoders, a person's, are not in
# it.
digest() {
	{
		printf 'asset %s\nsha256 %s\nrecipe %s\n' "$asset" "$sum" "$1"
		sort
	} | sha256sum | cut -d ' ' -f 1
}

# list_digest: the digest of the list that read_list read.
list_digest() {
	local name
	for name in "${names[@]}"; do
		echo "$name ${flag[$name]} ${source[$name]} ${commit[$name]}"
	done | digest "$recipe"
}

# ---------------------------------------------------------------- check

# check_flags PREFIX: each library flag of the configure line that FFmpeg
# embeds in its libavutil names an entry.
check_flags() {
	local f found='' line word name part
	local -A known=()
	for f in "$1"/lib/libavutil.so.[0-9]*; do
		if [ -f "$f" ]; then
			found=$f
			break
		fi
	done
	if [ -z "$found" ]; then
		problem "the $target archive has no libavutil"
		return
	fi
	# One file, so that no name comes before the line; every NUL is a line
	# end, so that it ends where the string does; read to its end, so that
	# tr is not killed by SIGPIPE.
	line=$({ tr '\0' '\n' <"$found" | awk '/--prefix=/ && !n { print; n = 1 }'; } 2>/dev/null) || line=''
	if [ -z "$line" ]; then
		problem "the $target libavutil holds no configure line"
		return
	fi
	for name in "${names[@]}"; do
		IFS=, read -ra part <<<"${flag[$name]}"
		for word in "${part[@]}"; do
			known[$word]=1
		done
	done
	read -ra part <<<"$line"
	for word in "${part[@]}"; do
		if [[ $word == --enable-* ]] && ! is_switch "$word" && [ -z "${known[$word]+x}" ]; then
			problem "$word of the $target archive has no entry in $list"
		fi
	done
}

# rust_paths -E|-P PATTERN FILE...: each match in the binary files, on its
# own line. Finding none is no failure; grep's own is (status 2: no PCRE, a
# limit of PCRE).
rust_paths() {
	local rc=0
	grep -hoa "$@" 2>/dev/null || rc=$?
	[ "$rc" -le 1 ]
}

# check_rust PREFIX DIR: Rust code leaves the paths of its sources in the
# libraries, one straight after the other: /rustc/<commit>/library/... for
# the standard library, and .../<name>-<version>/... in one of cargo's
# folders for a crate. Each commit and each crate found is a component of an
# entry.
check_rust() {
	local f name version std crates
	local -a libs=()
	local -A have=()
	for f in "$1"/lib/*.so.[0-9]*; do
		[ -L "$f" ] || [ ! -f "$f" ] || libs+=("$f")
	done
	[ "${#libs[@]}" -gt 0 ] || return 0
	while read -r f; do
		have[$f]=1
	done < <(for name in "${names[@]}"; do
		awk '
			$1 != "component" { next }
			$2 == "rust-std" { sub(/.*@/, "", $3); print $3 }
			sub(/^([^ ]*\/)?crate:/, "", $2) { print $2 }
		' "$2/$name/SOURCE" 2>/dev/null || true
	done)
	# Read before they are judged, so that a grep that fails is not taken
	# for one that finds nothing.
	if ! std=$(rust_paths -E '/rustc/[0-9a-f]{40}/library/' "${libs[@]}") ||
		! crates=$(rust_paths -P '(registry(/src)?/[\w.-]+|vendor|rust/deps)/\K[\w-]+?-\d+\.\d+\.\d+[\w.+-]*(?=/[\w./-]*?\.rs)' "${libs[@]}"); then
		problem "the Rust paths of the $target archive cannot be read"
		return
	fi
	while read -r f; do
		[ -z "$f" ] || [ -n "${have[$f]+x}" ] ||
			problem "Rust's standard library $f of the $target archive is a component of no entry in $list"
	done < <(cut -d/ -f3 <<<"$std" | sort -u)
	while IFS=@ read -r name version; do
		[ -z "$name" ] || [ -n "${have[$name@$version]+x}" ] ||
			problem "the crate $name $version of the $target archive is a component of no entry in $list"
	done < <(sed -E 's/-([0-9]+\.[0-9]+\.[0-9]+)/@\1/' <<<"$crates" | sort -u)
}

# check_notice DIR NAME: the folder of one entry.
check_notice() {
	local d=$1/$2 name=$2 f base got licences=0 odd=0 out
	if [ ! -d "$d" ] || [ -L "$d" ]; then
		problem "$name of $list has no notice folder"
		return
	fi
	while IFS= read -r -d '' f; do
		base=${f##*/}
		if [ -L "$f" ] || [ ! -f "$f" ] || [ ! -r "$f" ] || [[ $base == *[!A-Za-z0-9._+-]* ]]; then
			odd=1
			continue
		fi
		case ${base^^} in
		LICENSE* | LICENCE* | COPYING* | COPYRIGHT* | UNLICENSE*) licences=$((licences + 1)) ;;
		esac
		grep -q '[^[:space:]]' "$f" || problem "$base of $name is empty"
	done < <(find "$d" -mindepth 1 -maxdepth 1 -print0 2>/dev/null | sort -z)
	[ "$odd" = 0 ] ||
		problem "the notice of $name holds something that is not a plain file named with [A-Za-z0-9._+-]"
	[ "$licences" -gt 0 ] || problem "the notice of $name has no licence file"
	if [ ! -f "$d/SOURCE" ] || [ ! -r "$d/SOURCE" ]; then
		problem "the notice of $name has no SOURCE"
		return
	fi
	got=$(awk '$1 == "commit" { print $2; exit }' "$d/SOURCE")
	if [ -z "$got" ]; then
		problem "SOURCE of $name names no commit"
	elif [ "$got" != "${commit[$name]}" ]; then
		problem "the notice of $name is of $got, and $list has ${commit[$name]}"
	fi
	# A component's section starts at its exact header line, whatever a
	# licence text holds, and must hold some text before the next header. A
	# header that SOURCE does not list is of a component dropped from it.
	f=$d/THIRD-PARTY
	[ -f "$f" ] && [ -r "$f" ] || f=/dev/null
	out=$(awk '
		FNR == NR {
			if ($0 == "components: none") {
				said = 1
			} else if ($1 == "component" || $1 == "components:") {
				said = 1
				if ($1 != "component" || NF < 4) {
					print "short"
					next
				}
				head = $0
				sub(/^component /, "=== ", head)
				if (!(head in path)) {
					path[head] = $2
					order[++n] = head
				}
			}
			next
		}
		($0 in path) { cur = $0; next }
		/^=== / && NF >= 4 { cur = ""; next }
		cur != "" && /[^ \t\r]/ { text[cur] = 1 }
		END {
			if (!said) print "unsaid"
			for (i = 1; i <= n; i++) if (!(order[i] in text)) print "lacks", path[order[i]]
		}
	' "$d/SOURCE" "$f")
	while IFS= read -r got; do
		case $got in
		short) problem "SOURCE of $name has a component line that is not \"component <path> <origin> <spdx>\"" ;;
		unsaid) problem "SOURCE of $name lists no component and does not say \"components: none\"" ;;
		'lacks '*) problem "THIRD-PARTY of $name lacks ${got#lacks }" ;;
		esac
	done <<<"$out"
}

check() {
	local prefix=$1 dir=$2 name d
	read_list "$dir/$list"
	if [ -z "$derived" ]; then
		problem "$list has no \"# derived\" line"
	elif [ "$derived" != "$(list_digest)" ]; then
		problem "$list is not as it was derived: an entry was dropped, added or changed; run scripts/ffmpeg-notices.sh derive --verify $arch"
	fi
	if [ "$has_encoders" = 0 ]; then
		problem "$list has no encoders: line"
	elif [ -z "$encoders" ]; then
		problem "$list's encoders: line is empty"
	fi
	for name in "${names[@]}"; do
		[ "${spdx[$name]}" != NOASSERTION ] || problem "$list gives no licence for $name"
	done
	check_flags "$prefix"
	check_rust "$prefix" "$dir"
	for name in "${names[@]}"; do
		check_notice "$dir" "$name"
	done
	# A folder may be the other target's alone.
	for d in "$dir"/*/; do
		name=${d%/}
		name=${name##*/}
		if [ -z "${spdx[$name]+x}" ] &&
			! awk -v name="$name" '$1 == name { found = 1 } END { exit !found }' \
				"$dir/linux64.list" "$dir/linuxarm64.list" 2>/dev/null; then
			problem "a notice for $name is listed nowhere"
		fi
	done
	[ "$problems" = 0 ]
}

# ---------------------------------------------------------------- copy

copy() {
	local dir=$1 out=$2 name
	read_list "$dir/$list"
	mkdir -p "$out" 2>/dev/null || die 'the output folder cannot be made'
	for name in "${names[@]}"; do
		cp -R "$dir/$name" "$out/" 2>/dev/null || die "the notice of $name cannot be copied"
	done
	cp "$dir/$list" "$out/" 2>/dev/null || die "$list cannot be copied"
}

# ---------------------------------------------------------------- derive

# evaluate SCRIPT NAME: one line "<name> <flag|-> <source> <commit>" per
# source of a recipe script that is enabled for the target, "nosource"
# for one without any, nothing for a disabled one. It runs in a subshell in
# the recipe's folder. Exit 1: the script failed; 3: a source has no
# commit. What it runs may print on stdout; its stderr is the caller's to
# judge, since a helper missing inside "x || return -1" shows only there.
evaluate() (
	exec 3>&1 >/dev/null
	set +euo pipefail
	# The caller's environment is no source of the script.
	# shellcheck disable=SC2086 # the names of variables
	unset ${!SCRIPT_@}
	script=$1
	name=$2
	set -- "$target" "$variant" "$branch"
	# shellcheck disable=SC1091,SC2034 # the recipe's; SELF is its scripts'
	SELF=$script
	. util/vars.sh || exit 1
	# shellcheck disable=SC1090 # the recipe's
	. "$script" || exit 1
	ffbuild_enabled
	case $? in
	0) ;;
	1 | 255) exit 0 ;;
	*) exit 1 ;;
	esac
	flags=''
	configure=$(ffbuild_configure) || exit 1
	for word in $configure; do
		if [[ $word == --enable-* ]] && ! is_switch "$word"; then
			flags=${flags:+$flags,}$word
		fi
	done
	for i in '' 2 3 4 5 6 7 8 9; do
		repo=SCRIPT_REPO$i
		url=SCRIPT_URL$i
		at=''
		if [ -n "${!repo:-}" ]; then
			from=${!repo}
			for v in "SCRIPT_COMMIT$i" "SCRIPT_TAG$i" "SCRIPT_REV$i"; do
				at=${at:-${!v:-}}
			done
		elif [ -n "${!url:-}" ]; then
			from=${!url}
			v=SCRIPT_SHA$i
			at=${!v:-}
		elif [ -n "$i" ]; then
			break
		else
			echo nosource >&3
			exit 0
		fi
		[ -n "$at" ] || exit 3
		echo "$name${i:+-$i} ${flags:--} $from $at" >&3
		# The flag names the script's first source.
		flags=''
	done
)

# derive_entries DIR: the recipe's entries, one line "<name> <flag|->
# <source> <commit>" each, sorted by name, into $work/entries.
derive_entries() {
	local script name rc
	(
		cd "$1"
		for script in scripts.d/*.sh scripts.d/*/*.sh; do
			[ -f "$script" ] || continue
			name=$(basename "$script" .sh)
			name=${name#[0-9][0-9]-}
			rc=0
			evaluate "$script" "$name" >"$work/out" 2>"$work/err" </dev/null || rc=$?
			[ "$rc" != 3 ] || die "the recipe script of $name names a source without its commit"
			[ "$rc" = 0 ] && [ ! -s "$work/err" ] || die "the recipe script of $name cannot be evaluated"
			if [ "$(cat "$work/out")" = nosource ]; then
				note "$name is enabled and names no source: it is not on the list"
			else
				cat "$work/out"
			fi
		done
	) >"$work/raw" || exit 1
	[ -s "$work/raw" ] || die 'the recipe builds nothing for this target'
	# A library built twice (freetype, before and after harfbuzz) is one
	# entry, with the flags of both.
	awk '
		($1 in at) && at[$1] != $3 " " $4 { print $1 >"/dev/stderr"; exit 1 }
		!($1 in at) { at[$1] = $3 " " $4; order[++n] = $1 }
		$2 != "-" { flags[$1] = flags[$1] (flags[$1] == "" ? "" : ",") $2 }
		END { for (i = 1; i <= n; i++) { k = order[i]; print k, (flags[k] == "" ? "-" : flags[k]), at[k] } }
	' "$work/raw" 2>"$work/err" | sort -k1,1 >"$work/entries" ||
		die "two recipe scripts build $(head -n 1 "$work/err") from different sources"
}

# derive_recipe DIR: work, a temporary folder; the recipe's folder, DIR or
# a clone of the release's tag; and rev, its commit ("local" for a folder
# that is no git checkout). Then the entries.
derive_recipe() {
	local dir=$1
	unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
	work=$(mktemp -d 2>/dev/null) || die 'a work folder cannot be made'
	trap 'rm -rf "${work:?}"' EXIT
	trap 'exit 1' HUP INT TERM
	if [ -z "$dir" ]; then
		dir=$work/recipe
		git -c advice.detachedHead=false clone -q --depth 1 --branch "$release" \
			"$recipe_url" "$dir" >/dev/null 2>&1 || die "the recipe cannot be cloned at its tag $release"
	fi
	[ -f "$dir/util/vars.sh" ] && [ -d "$dir/scripts.d" ] ||
		die 'the recipe folder holds no util/vars.sh or no scripts.d'
	rev=local
	if [ -e "$dir/.git" ]; then
		rev=$(git -C "$dir" rev-parse HEAD 2>/dev/null) || die "the recipe's commit cannot be read"
	fi
	derive_entries "$dir"
}

derive() {
	local name flags from at
	derive_recipe "$1"
	echo "# asset $asset"
	echo "# sha256 $sum"
	echo "# recipe $recipe_url $rev"
	echo "# derived $(digest "$rev" <"$work/entries")"
	echo 'encoders:'
	while read -r name flags from at; do
		echo "$name NOASSERTION $flags $from $at"
	done <"$work/entries"
}

verify() {
	local dir=$1 name flags from at mine
	local -A built=()
	read_list "$2"
	derive_recipe "$dir"
	[ "$recipe" = "$rev" ] ||
		problem "$list was derived from the recipe's commit ${recipe:-unknown}, not $rev"
	while read -r name flags from at; do
		built[$name]="$flags $from $at"
	done <"$work/entries"
	for name in "${names[@]}"; do
		mine="${flag[$name]} ${source[$name]} ${commit[$name]}"
		if [ -z "${built[$name]+x}" ]; then
			problem "$list names $name, which the recipe does not build"
		elif [ "${built[$name]}" != "$mine" ]; then
			problem "$list has $name as $mine; the recipe gives ${built[$name]}"
		fi
	done
	while read -r name _; do
		[ -n "${spdx[$name]+x}" ] || problem "$list lacks $name"
	done <"$work/entries"
	# The digest is given once the entries are the recipe's, never before.
	if [ "$problems" = 0 ] && [ "$derived" != "$(list_digest)" ]; then
		problem "$list needs the line: # derived $(list_digest)"
	fi
	[ "$problems" = 0 ]
}

# ---------------------------------------------------------------- main

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
command=${1-}
[ $# -eq 0 ] || shift
case $command in
check)
	[ $# -eq 3 ] || usage
	set_arch "$1"
	check "$2" "$3"
	;;
copy)
	[ $# -eq 3 ] || usage
	set_arch "$1"
	copy "$2" "$3"
	;;
derive)
	verify=0
	from=''
	while :; do
		case ${1-} in
		--verify)
			verify=1
			shift
			;;
		--recipe)
			[ -n "${2-}" ] || usage
			from=$2
			shift 2
			;;
		*) break ;;
		esac
	done
	[ $# -eq $((1 + verify)) ] || usage
	set_arch "$1"
	if [ "$verify" = 1 ]; then
		verify "$from" "$2"
	else
		derive "$from"
	fi
	;;
*) usage ;;
esac
