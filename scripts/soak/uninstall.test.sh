#!/bin/sh
# Tests scripts/soak/uninstall.sh against a fake root and shims (testlib.sh):
# the seven lines, a measure that changes nothing, and a removal of what
# install.sh made and nothing else.
#
# usage: sh scripts/soak/uninstall.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

keys='measured-at
dvr-bytes
state-other-bytes
webhook-file-bytes
webhook-file-limit
secret-files
secret-journal-lines'

# value KEY: its value in the last run's output.
value() {
	while IFS= read -r line; do
		case $line in
		"$1 "*) printf '%s\n' "${line#* }" ;;
		esac
	done <<OUTPUT
$OUT
OUTPUT
}

# holds NAME SECRET-FILES SECRET-LINES: the last run printed the seven lines,
# in order, each a number, and these counts.
holds() {
	printed=''
	while IFS= read -r line; do
		printed=$printed${line%% *}$nl
		case ${line%% *}:${line#* } in
		*[!a-z-]*:* | :*) number='' ;;
		*:-1) number=1 ;;
		*:*[!0-9]* | *:) number='' ;;
		*) number=1 ;;
		esac
		[ -n "$number" ] || bad "$1: a line is no key and number$nl$OUT"
	done <<OUTPUT
$OUT
OUTPUT
	same "$1: the keys" "$printed" "$keys$nl"
	same "$1: the limit" "$(value webhook-file-limit)" 4194304
	same "$1: the secrets" "$(value secret-files) $(value secret-journal-lines)" "$2 $3"
}

# fill BYTES FILE
fill() { head -c "$1" /dev/zero >"$2"; }

# fresh_install [API]: an install, state its state directory, and fresh the
# system before it, which is the same one whatever API is.
fresh_install() {
	prepared new_install "${1-127.0.0.1:28081}"
	state=$ROOT/var/lib/openstreamer
}
new_install() {
	new_case "$1"
	fresh=$(snapshot)
	installed
}

fresh_install
mkdir -p "$state/dvr" "$state/.nv" "$ROOT/tmp/ostx-wm-1-1"
run_script uninstall "$DATA" --measure
want 'the measure of empty directories' 0
holds 'nothing found' 0 0
dvr=$(value dvr-bytes)
other=$(value state-other-bytes)
hooks=$(value webhook-file-bytes)

fill 3000 "$state/dvr/chunk"
fill 500 "$state/assets/mark"
fill 300 "$state/.nv/cache"
fill 200 "$ROOT/tmp/ostx-wm-1-1/mark"
fill 700 "$state/webhooks/events"
# Another program's temporary file is not the transcoder's.
fill 999 "$ROOT/tmp/other"
before=$(snapshot)
now=$(date +%s)
run_script uninstall "$DATA" --measure
want 'the measure' 0
holds 'the measure' 0 0
same 'the sizes' \
	"$(($(value dvr-bytes) - dvr)) $(($(value state-other-bytes) - other)) $(($(value webhook-file-bytes) - hooks))" \
	'3000 1000 700'
late=$(($(value measured-at) - now))
if [ "$late" -lt 0 ] || [ "$late" -gt 5 ]; then
	bad "measured-at is $late s off"
fi
same 'it says nothing else' "$ERR" ''
first=$OUT
run_script uninstall "$DATA" --measure
want 'the measure again' 0
same 'the same lines' "$(printf '%s\n' "$OUT" | sed 1d)" "$(printf '%s\n' "$first" | sed 1d)"
same 'it changed nothing' "$(snapshot)" "$before"
same 'it ran nothing that changes a system' "$(trace)" ''
[ -e "$S/active" ] || bad 'the measure stopped the service'

# A state directory without recordings, and a host with no temporary
# directory.
mv "$state/dvr" "$T/case/dvr"
run_script uninstall "$DATA" --measure
same 'no recording yet' "$CODE $(value dvr-bytes)" '0 0'
mv "$ROOT/tmp" "$T/case/fake-tmp"
size=$(cd "$state" && du -sb assets geoip .nv | awk '{ sum += $1 } END { print sum }')
run_script uninstall "$DATA" --measure
same 'no temporary directory' "$CODE $(value state-other-bytes)" "0 $size"
mkdir "$ROOT/tmp"

# Canaries: two files of the state and one of the media count; the config
# and another program's state hold one too, and do not.
echo "x $CANARY x" >"$state/webhooks/events"
mkdir "$state/dvr"
printf 'a\0%s\0b\n%s\n' "$SECRET" "$CANARY" >"$state/dvr/chunk"
echo "$SECRET" >"$ROOT/srv/media/clip"
printf 'clean\nurl %s\n%s %s\nclean\n' "$CANARY" "$SECRET" "$CANARY" >"$S/journal"
grep -rqF "$CANARY" "$ROOT/etc/openstreamer" || bad 'the config holds no canary'
run_script uninstall "$DATA" --measure
want 'the canaries' 0
holds 'the canaries' 3 2

# The user's scan.list may go away under the measure, which counts from a copy
# of its own. A list that is gone is an error, where a file of the state that
# is gone is none.
shim du <<'SHIM'
[ "$TMPDIR" = "${2%/*}" ] || "$rm_real" -f "$DATA/scan.list"
exec "$real" "$@"
SHIM
cp "$DATA/scan.list" "$T/case/scan.list"
run_script uninstall "$DATA" --measure
[ ! -e "$DATA/scan.list" ] || bad 'the shim left scan.list'
want 'scan.list goes away' 0
holds 'scan.list goes away' 3 2
cp "$T/case/scan.list" "$DATA/scan.list"
rm "${T:?}/bin/du"
if (. "$HERE/lib.sh" && work=$T/case && echo "$CANARY" | count_matches lines "$T/case/none") >"$T/out"; then
	bad 'the lines are counted without a list'
fi
same 'no count without a list' "$(cat "$T/out")" ''

# failing NAME EXIT TEXT: NAME runs, then says TEXT and exits EXIT, when it
# reads the state directory.
failing() {
	shim "$1" <<SHIM
"\$real" "\$@"
code=\$?
case "\$*" in
*-rlF* | *-sb*/openstreamer/*)
	echo "$1: $3" >&2
	exit $2
	;;
esac
exit \$code
SHIM
}
# A live server deletes files under the reads, which is no error. Another one
# is, and then no line is printed.
for row in 'grep 2' 'du 1'; do
	name=${row% *}
	failing "$name" "${row#* }" "cannot access 'x/y': No such file or directory"
	run_script uninstall "$DATA" --measure
	want "$name: a file is gone" 0
	holds "$name: a file is gone" 3 2
	failing "$name" "${row#* }" 'x/y: Permission denied'
	run_script uninstall "$DATA" --measure
	want "$name: a file cannot be read" 1 'cannot be read'
	same "$name: no line" "$OUT" ''
	rm "${T:?}/bin/${name:?}"
done
: >"$S/journal-fails"
run_script uninstall "$DATA" --measure
want 'the journal cannot be read' 1 'the journal cannot be read'
same 'the journal cannot be read: no line' "$OUT" ''

# The removal goes on where the measure stops.
failing du 1 'x/y: Permission denied'
run_script uninstall "$DATA" --yes
want 'the removal without a reading' 0
holds 'the removal without a reading' 3 -1
same 'its sizes' "$(value dvr-bytes) $(value state-other-bytes) $(value webhook-file-bytes)" '-1 -1 -1'
rm "${T:?}/bin/du"
same 'the system is as before the install' "$(snapshot)" "$fresh"

shim du <<'SHIM'
for a; do
	case $a in
	-*b*)
		echo 'du: invalid option' >&2
		exit 1
		;;
	esac
done
exec "$real" "$@"
SHIM
fresh_install
run_script uninstall "$DATA" --measure
want 'a du without -b' 1 'du has no -b'
rm "${T:?}/bin/du"

# The removal, with the drop-in, and nothing found.
fresh_install 172.17.0.1:28081
mkdir "$state/dvr"
fill 3000 "$state/dvr/chunk"
echo copy >"$ROOT/etc/openstreamer/openstreamer.yaml.before"
run_script uninstall "$DATA" --yes
want 'the removal' 0
holds 'the removal' 0 0
if [ "$(value dvr-bytes)" -lt 3000 ]; then
	bad 'it measured after the removal'
fi
same 'the system is as before' "$(snapshot)" "$fresh"
same 'and the users' "$(cat "$S/users")" 'root:x:0:0:root:/root:/bin/sh'
same 'what it ran' "$(trace)" 'systemctl disable --now openstreamer
rm -f /etc/systemd/system/openstreamer.service /etc/systemd/system/openstreamer.service.d/soak-docker.conf
rmdir /etc/systemd/system/openstreamer.service.d
systemctl daemon-reload
rm -f /usr/local/bin/openstreamer /usr/local/bin/ostranscoder
rm -rf /usr/local/lib/openstreamer
rm -rf /etc/openstreamer /var/lib/openstreamer /srv/media
userdel openstreamer'
if [ -e "$S/active" ]; then
	bad 'the service runs'
fi
same 'one line a step' "$ERR" 'soak: stop and disable the service: done
soak: remove the unit: done
soak: remove the programs: done
soak: remove the config, the state and the media: done
soak: remove the service user: done'

# A drop-in of another hand stays.
fresh_install
mkdir "$ROOT/etc/systemd/system/openstreamer.service.d"
echo other >"$ROOT/etc/systemd/system/openstreamer.service.d/other.conf"
run_script uninstall "$DATA" --yes
want "another hand's drop-in" 0 'stays beside the unit'
[ -f "$ROOT/etc/systemd/system/openstreamer.service.d/other.conf" ] || bad "another hand's drop-in was removed"

# An install that failed after its first step is removed.
fresh_install
mkdir "$T/case/aside"
mv "$ROOT/etc/systemd/system/openstreamer.service" "$ROOT/etc/openstreamer" "$ROOT/srv/media" "$T/case/aside/"
run_script uninstall "$DATA" --measure
want 'half an install: the measure' 1 'not whole'
run_script uninstall "$DATA" --yes
want 'half an install: the removal' 0
same 'half an install is removed' "$(snapshot)" "$fresh"

# scan.list: missing, empty, or with an empty line, which matches every line.
for list in missing empty blank only-blank; do
	fresh_install
	case $list in
	missing) rm "${DATA:?}/scan.list" ;;
	empty) : >"$DATA/scan.list" ;;
	blank) printf '%s\n\n%s\n' "$CANARY" "$SECRET" >"$DATA/scan.list" ;;
	only-blank) echo >"$DATA/scan.list" ;;
	esac
	run_script uninstall "$DATA" --measure
	want "scan.list $list: the measure" 1 'scan.list is missing, is empty or holds an empty line'
	same "scan.list $list: no line" "$OUT" ''
	run_script uninstall "$DATA" --yes
	want "scan.list $list: the removal" 0
	holds "scan.list $list" -1 -1
	same "scan.list $list: all is removed" "$(snapshot)" "$fresh"
done
fresh_install
run_script uninstall "$DATA/none" --yes
want 'no data directory' 0
holds 'no data directory' -1 -1

for mode in --measure --yes; do
	fresh_install
	before=$(snapshot)
	echo 1000 >"$S/uid"
	run_script uninstall "$DATA" "$mode"
	want "$mode: not root" 1 'run this as root'
	echo 0 >"$S/uid"
	for user in 'openstreamer:x:990:990::/x:/bin/sh' 'openstreamer:x:990:990:osv2 soak 2:/x:/bin/sh' ''; do
		printf '%s\n' "$user" >"$S/users"
		run_script uninstall "$DATA" "$mode"
		want "$mode: the user's comment is [$(printf '%s\n' "$user" | cut -d: -f5)]" 1 "not the soak's"
	done
	same "$mode: a refusal changes nothing" "$(snapshot)$(trace)" "$before"
done

fresh_install
before=$(snapshot)
usage_row() {
	run_script uninstall "$@"
	same "usage: $# arguments" "$CODE" 2
}
usage_row
usage_row "$DATA"
usage_row --yes
usage_row "$DATA" --measure --yes
usage_row "$DATA" --yes --yes
usage_row "$DATA" --purge
usage_row "$DATA" ''
usage_row --yes "$DATA"
same 'a usage error changes nothing' "$(snapshot)$(trace)" "$before"

finish
