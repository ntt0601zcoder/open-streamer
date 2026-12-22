#!/bin/sh
# Installs the release that the soak runs, as docs/how-to/run-as-a-service.md
# installs an archive; lib.sh's SOAK_DEVIATIONS lists the differences.
#
# usage: sudo sh scripts/soak/install.sh DATA
#
# DATA is the soak's data directory. Read from it: plan.env (the version, the
# archive and its SHA-256, the API's address, whether NVENC is used),
# release/<archive>, openstreamer.yaml, tls/cert.pem, tls/key.pem and
# geoip/country.mmdb.
#
# It refuses, and changes nothing, when it is not run as root; when a file of
# DATA is missing; when the archive is not plan.env's; when NVENC is to be
# used and has a session open; or when any part of the install layout, or the
# user openstreamer, exists. uninstall.sh DATA --yes removes what it
# installed, after a failure halfway too.
#
# stdout: one line for each step done, never a path or a value
# stderr: "soak: ..." on a refusal or a failure
# exit:   1 refused or failed; 2 usage
set -eu

. "$(dirname -- "$0")/lib.sh"

usage='usage: sudo sh scripts/soak/install.sh DATA'
[ "$#" -eq 1 ] || usage_error "$usage"
case $1 in
'' | -*) usage_error "$usage" ;;
esac
need_root
data=$(CDPATH='' cd -- "$1" 2>/dev/null && pwd) || fail 'the data directory cannot be read'
read_plan "$data"
check_plan
for f in openstreamer.yaml tls/cert.pem tls/key.pem geoip/country.mmdb; do
	[ -f "$data/$f" ] || fail 'a file that ossoak init writes is missing from the data directory'
done
for f in "$bin" "$bundle" "$link" "$etc" "$state" "$media" "$unit" "$dropin_dir"; do
	if [ -e "$f" ] || [ -L "$f" ]; then
		fail 'a part of the install layout exists already'
	fi
done
if getent passwd openstreamer >/dev/null 2>&1; then
	fail 'the user openstreamer exists already'
fi
nvenc_idle || fail 'NVENC is in use, or its sessions cannot be counted'
make_work
unpack "$data"

doing 'create the service user'
run useradd --system --user-group --home-dir /var/lib/openstreamer --no-create-home \
	--comment "$soak_comment" openstreamer
hint='uninstall.sh with --yes removes what is installed so far'
did

doing 'create the directories'
run install -d -o openstreamer -g openstreamer -m 0750 "$etc" "$etc/tls"
run install -d -o openstreamer -g openstreamer -m 0750 "$state" "$media"
run install -d -o openstreamer -g openstreamer -m 0750 "$state/assets" "$state/webhooks" "$state/geoip"
did

doing 'install the country database'
run install -o openstreamer -g openstreamer -m 0640 "$data/geoip/country.mmdb" "$state/geoip/country.mmdb"
did

doing 'install the server'
run install -m 0755 openstreamer "$bin"
did

doing 'install the transcoder'
run install -d -m 0755 "$bundle"
run install -m 0755 ostranscoder "$bundle/ostranscoder"
run cp -R lib LICENSE* "$bundle/"
run ln -sf /usr/local/lib/openstreamer/ostranscoder "$link"
did

doing 'install the config file'
run install -o openstreamer -g openstreamer -m 0600 "$data/openstreamer.yaml" "$etc/openstreamer.yaml"
did

doing 'install the TLS pair'
run install -o openstreamer -g openstreamer -m 0644 "$data/tls/cert.pem" "$etc/tls/cert.pem"
run install -o openstreamer -g openstreamer -m 0600 "$data/tls/key.pem" "$etc/tls/key.pem"
did

doing 'install the unit'
cat >"$work/openstreamer.service" <<'UNIT'
[Unit]
Description=Open Streamer
Wants=network-online.target
After=network-online.target

[Service]
User=openstreamer
Group=openstreamer
ExecStart=/usr/local/bin/openstreamer -config /etc/openstreamer/openstreamer.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
run install -m 0644 "$work/openstreamer.service" "$unit"
did

if [ "$plan_api" != 127.0.0.1:28081 ]; then
	doing 'start the unit after Docker'
	cat >"$work/soak-docker.conf" <<'DROPIN'
[Unit]
After=docker.service
Wants=docker.service
DROPIN
	run install -d -m 0755 "$dropin_dir"
	run install -m 0644 "$work/soak-docker.conf" "$dropin"
	did
fi

doing 'start the service'
run systemctl daemon-reload
run systemctl enable --now openstreamer
did

check_health
