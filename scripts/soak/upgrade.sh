#!/bin/sh
# Replaces the soaked build with the one that plan.env names now, as
# docs/how-to/upgrade.md does from an archive; lib.sh's SOAK_DEVIATIONS lists
# the differences.
#
# usage: sudo sh scripts/soak/upgrade.sh DATA
#
# DATA is the soak's data directory, of which plan.env and release/<archive>
# are read. The archive is checked and unpacked before the service stops.
#
# It refuses, and changes nothing, when it is not run as root, when the
# install is not the soak's or not whole, or when the archive is not
# plan.env's. When NVENC is used and still has a session open 10 s after the
# stop, it starts the old build again, replaces nothing and exits 1.
#
# stdout: one line for each step done, never a path or a value
# stderr: "soak: ..." on a refusal or a failure
# exit:   1 refused or failed; 2 usage
set -eu

. "$(dirname -- "$0")/lib.sh"

usage='usage: sudo sh scripts/soak/upgrade.sh DATA'
[ "$#" -eq 1 ] || usage_error "$usage"
case $1 in
'' | -*) usage_error "$usage" ;;
esac
need_root
soak_user || fail "the user openstreamer is not the soak's"
if [ ! -f "$bin" ] || [ ! -d "$bundle" ] || [ ! -f "$etc/openstreamer.yaml" ] || [ ! -f "$unit" ]; then
	fail "the soak's install is not whole"
fi
data=$(CDPATH='' cd -- "$1" 2>/dev/null && pwd) || fail 'the data directory cannot be read'
read_plan "$data"
check_plan
make_work
unpack "$data"

doing 'keep a copy of the config file'
run cp -p "$etc/openstreamer.yaml" "$etc/openstreamer.yaml.before"
did

doing 'stop the server'
run systemctl stop openstreamer
hint='the server is stopped: run this script again'
did

tries=0
until nvenc_idle; do
	tries=$((tries + 1))
	if [ "$tries" -gt 10 ]; then
		doing 'start the old build again'
		run rm -f "${etc:?}/openstreamer.yaml.before"
		run systemctl start openstreamer
		hint=''
		did
		fail 'NVENC is still in use 10 s after the stop: nothing was replaced'
	fi
	sleep 1
done

doing 'replace the server'
run install -m 0755 openstreamer "$bin"
did

doing 'replace the transcoder'
run install -m 0755 ostranscoder "$bundle/ostranscoder"
run rm -rf "${bundle:?}/lib" "${bundle:?}"/LICENSE*
run cp -R lib LICENSE* "$bundle/"
did

doing 'start the server'
run systemctl start openstreamer
hint=''
did

check_health
