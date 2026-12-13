#!/bin/sh
# The release's archives (R-RL7): one per platform directory of STAGE,
# deterministic, so that two runs over one input give one SHA256SUMS.
# build.sh calls it; it publishes nothing.
#
# usage: sh scripts/release/archives.sh TAG STAGE DIST
#   TAG     vMAJOR.MINOR.PATCH
#   STAGE   one directory per platform name (name-arch, as platforms.txt
#           names it), holding that platform's files
#   DIST    where the archives go; made when missing
# env:    SOURCE_DATE_EPOCH, every entry's mtime, in seconds (required)
# writes: DIST/open-streamer-TAG-<name>.tar.gz, or .zip when
#         STAGE/<name>/openstreamer.exe exists, replacing an older one;
#         every entry is under open-streamer-TAG-<name>/
# rules:  entries sorted bytewise; mtime SOURCE_DATE_EPOCH; owner and group
#         0; directories, and files with an execute bit in STAGE, 0755;
#         other files 0644; ustar and gzip -n; zip -X with TZ=UTC and no
#         directory entries. STAGE may hold only directories and regular
#         files, named with [A-Za-z0-9._+-]: a symlink could point out of
#         the archive, and zip reads its list one name per line.
# stdout: nothing
# stderr: "release: ..." on a refusal; tar's, gzip's and zip's own text is
#         not shown: it can hold a host path
# exit:   1 refused (nothing is written before every check passed); 2 usage
set -eu
LC_ALL=C
export LC_ALL

usage='usage: sh scripts/release/archives.sh TAG STAGE DIST'
if [ "$#" -ne 3 ] || [ -z "$1" ] || [ -z "$2" ] || [ -z "$3" ]; then
	echo "$usage" >&2
	exit 2
fi
tag=$1
stage=$2
dist=$3

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
. "$here/lib.sh"

is_final "$tag" || fail 'the version is not vMAJOR.MINOR.PATCH'
case ${SOURCE_DATE_EPOCH-} in
'') fail 'SOURCE_DATE_EPOCH is not set' ;;
*[!0-9]*) fail 'SOURCE_DATE_EPOCH is not a number of seconds' ;;
esac
epoch=$SOURCE_DATE_EPOCH

if [ ! -d "$stage" ] || [ -L "$stage" ]; then
	fail 'the stage is not a directory'
fi
stage=$(CDPATH='' cd -- "$stage" && pwd)
# Searched from inside, so that the stage's own path is never judged or
# printed.
odd=$(cd "$stage" && find . ! -type d ! -type f -print 2>/dev/null) || fail 'the stage cannot be read'
[ -z "$odd" ] || fail 'the stage holds a symlink or a special file'
odd=$(cd "$stage" && find . -name '*[!A-Za-z0-9._+-]*' -print 2>/dev/null) || fail 'the stage cannot be read'
[ -z "$odd" ] || fail 'the stage holds a file name outside [A-Za-z0-9._+-]'
names=$(cd "$stage" && ls -A)
[ -n "$names" ] || fail 'the stage holds no platform'
# The names hold no blank and no glob character (checked above): the list
# splits safely.
for name in $names; do
	if ! printf '%s\n' "$name" | grep -Eqx '[a-z0-9]+-[a-z0-9]+' || [ ! -d "$stage/$name" ]; then
		fail "the stage holds something that is not a platform's directory"
	fi
done

work=$(mktemp -d 2>/dev/null) || fail 'a work directory cannot be made'
trap 'rm -rf -- "${work:?}"' EXIT
trap 'exit 1' HUP INT TERM
work=$(CDPATH='' cd -- "$work" && pwd)

mkdir -p -- "$dist" 2>/dev/null || fail 'DIST cannot be made'
dist=$(CDPATH='' cd -- "$dist" && pwd)

for name in $names; do
	top=open-streamer-$tag-$name
	cp -R -- "$stage/$name" "$work/$top" 2>/dev/null || fail 'the stage cannot be read'
	# The modes come from the stage, not from the copy, which the caller's
	# umask may have cut.
	(cd "$stage/$name" && find . -type f \( -perm -0100 -o -perm -0010 -o -perm -0001 \) -print) >"$work/exec.list" ||
		fail 'the stage cannot be read'
	(cd "$work/$top" && find . -type d -exec chmod 0755 {} + && find . -type f -exec chmod 0644 {} +) ||
		fail "the archive of $name cannot be written"
	while IFS= read -r f; do
		chmod 0755 "$work/$top/$f" || fail "the archive of $name cannot be written"
	done <"$work/exec.list"
	find "$work/$top" -exec touch -d "@$epoch" {} + 2>/dev/null || fail "the archive of $name cannot be written"

	if [ -f "$work/$top/openstreamer.exe" ]; then
		file=$dist/$top.zip
		# zip would update an older archive in place. rm's own message names
		# the path (a directory of that name).
		rm -f -- "${file:?}" 2>/dev/null || fail "the archive of $name cannot be written"
		(cd "$work" && find "$top" -type f -print) >"$work/zip.list" || fail "the archive of $name cannot be written"
		sort -o "$work/zip.list" "$work/zip.list"
		(cd "$work" && TZ=UTC zip -X -D -q -@ "$file" <"$work/zip.list") >/dev/null 2>&1 ||
			fail "the archive of $name cannot be written"
	else
		file=$dist/$top.tar.gz
		# A read-only file of that name is replaced; a directory is refused.
		# Neither rm's message nor the shell's for the redirection, which
		# is opened after stderr goes to /dev/null, names the path.
		rm -f -- "${file:?}" 2>/dev/null || fail "the archive of $name cannot be written"
		# A pipe hides tar's status: each side leaves a mark when it fails.
		rm -f -- "$work/failed"
		{
			tar --format=ustar --sort=name --mtime="@$epoch" --owner=0 --group=0 --numeric-owner \
				-C "$work" -cf - "$top" 2>/dev/null || : >"$work/failed"
		} | {
			gzip -n -9 2>/dev/null >"$file" || : >"$work/failed"
		}
		[ ! -e "$work/failed" ] || fail "the archive of $name cannot be written"
	fi
	rm -rf -- "${work:?}/${top:?}"
done
