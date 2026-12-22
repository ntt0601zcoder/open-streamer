#!/bin/sh
# Measures what the soak left on the disk and in the journal, or measures it
# and removes the install.
#
# usage: sudo sh scripts/soak/uninstall.sh DATA --measure
#        sudo sh scripts/soak/uninstall.sh DATA --yes
#
# DATA is the soak's data directory, of which scan.list is read: the soak's
# secrets, one a line.
#
# --measure  reads, and changes nothing: it runs beside the live server, and
#            again as often as wanted. It needs a whole install and a
#            scan.list with a line and no empty one, and fails when anything
#            cannot be read.
# --yes      stops and disables the service, measures for the record, and
#            removes for good what install.sh made: the unit, the programs,
#            the config, the state with the recordings, the VOD files and the
#            user. What cannot be read prints -1, and so do both secret
#            counts without a usable scan.list: neither keeps the install.
#            After a failure it can be run again.
#
# Both refuse unless the user openstreamer is the soak's.
#
# stdout: seven lines "key value", printed at once:
#   measured-at           seconds since 1970, just before the recordings
#   dvr-bytes             the recordings
#   state-other-bytes     the rest of the state directory but the webhook
#                         files, and the transcoder's directories in /tmp
#   webhook-file-bytes    the webhook files
#   webhook-file-limit    four files of 1 MiB
#   secret-files          the files of the state and the media directories
#                         that hold a line of scan.list; the config holds
#                         them by design, and is not read
#   secret-journal-lines  the lines of the unit's journal that hold one
# stderr: one line for each step done; "soak: ..." on a refusal or a failure;
#         never a path or a value
# exit:   1 refused or failed; 2 usage
set -eu

. "$(dirname -- "$0")/lib.sh"

usage='usage: sudo sh scripts/soak/uninstall.sh DATA --measure
       sudo sh scripts/soak/uninstall.sh DATA --yes'
[ "$#" -eq 2 ] || usage_error "$usage"
case $1 in
'' | -*) usage_error "$usage" ;;
esac
case $2 in
--measure | --yes) mode=$2 ;;
*) usage_error "$usage" ;;
esac
need_root
soak_user || fail "the user openstreamer is not the soak's"
make_work
# The copy is what is checked and counted with: the data directory is a
# user's, whose file could change or go away between the two.
scan=$work/scan.list
scan_ok=''
if [ -f "$1/scan.list" ] && cat 2>/dev/null <"$1/scan.list" >"$scan" && scan_list_ok "$scan"; then
	scan_ok=1
fi
if [ -z "$scan_ok" ] && [ "$mode" = --measure ]; then
	fail 'scan.list is missing, is empty or holds an empty line'
fi
if [ "$mode" = --measure ]; then
	# Without them every count below would be 0, and pass for a clean one.
	if [ ! -d "$state" ] || [ ! -d "$media" ]; then
		fail "the soak's install is not whole"
	fi
fi
need_du

if [ "$mode" = --yes ]; then
	doing 'stop and disable the service'
	if [ -f "$unit" ]; then
		run systemctl disable --now openstreamer
	fi
	did >&2
fi

# unread WHAT: a value that could not be read stops the measure, not the
# removal.
unread() {
	[ "$mode" = --yes ] || fail "$1 cannot be read"
}

measured_at=$(date +%s)
dvr=$(bytes du -sb "$state/dvr") || {
	unread 'the recordings'
	dvr=-1
}
other=$(bytes find "$state" -mindepth 1 -maxdepth 1 ! -name dvr ! -name webhooks -exec du -sb {} +) || {
	unread 'the state directory'
	other=-1
}
private=$(bytes find "$root/tmp" -mindepth 1 -maxdepth 1 -name 'ostx-*' -exec du -sb {} +) || {
	unread "the transcoder's directories"
	private=-1
}
if [ "$other" = -1 ] || [ "$private" = -1 ]; then
	other=-1
else
	other=$(printf '%s\n' "$other" "$private" | awk '{ sum += $1 } END { printf "%.0f\n", sum }')
fi
webhooks=$(bytes du -sb "$state/webhooks") || {
	unread 'the webhook files'
	webhooks=-1
}
files=-1
lines=-1
if [ -n "$scan_ok" ]; then
	files=$(count_matches files "$scan" "$state" "$media") || {
		unread 'a file of the state or the media directory'
		files=-1
	}
	# A pipeline has only its last status: a journal that cannot be read
	# must not pass for a clean one.
	lines=$({ journalctl -u openstreamer -o cat 2>/dev/null || : >"$work/no-journal"; } |
		count_matches lines "$scan") || : >"$work/no-journal"
	if [ -e "$work/no-journal" ]; then
		unread 'the journal'
		lines=-1
	fi
fi
cat <<LINES
measured-at $measured_at
dvr-bytes $dvr
state-other-bytes $other
webhook-file-bytes $webhooks
webhook-file-limit $((4 * 1048576))
secret-files $files
secret-journal-lines $lines
LINES
if [ "$mode" = --measure ]; then
	exit 0
fi

hint='run this script again'
doing 'remove the unit'
run rm -f "${unit:?}" "${dropin:?}"
if [ -d "$dropin_dir" ] && ! rmdir "$dropin_dir" 2>/dev/null; then
	printf 'soak: a drop-in of another hand stays beside the unit\n' >&2
fi
run systemctl daemon-reload
did >&2

doing 'remove the programs'
run rm -f "${bin:?}" "${link:?}"
run rm -rf "${bundle:?}"
did >&2

doing 'remove the config, the state and the media'
run rm -rf "${etc:?}" "${state:?}" "${media:?}"
did >&2

# The last step: this script knows the install by its user.
doing 'remove the service user'
run userdel openstreamer
did >&2
