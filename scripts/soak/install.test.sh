#!/bin/sh
# Tests scripts/soak/install.sh against a fake root and shims (testlib.sh):
# its steps are the commands of the docs' pages but for SOAK_DEVIATIONS, and
# a refusal changes nothing.
#
# usage: sh scripts/soak/install.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

# The docs' commands: the archive is unpacked as the tutorial does, the TLS
# pair goes in place after the config file, under the soak's names.
docs_install() {
	docs_steps getting-started/install.md 'Install a release archive' '' | grep '^tar '
	docs_steps how-to/run-as-a-service.md Steps '' | while IFS= read -r command; do
		printf '%s\n' "$command"
		case $command in
		*' /etc/openstreamer/openstreamer.yaml')
			docs_steps how-to/enable-tls.md Steps 'Put the pair in place' |
				sed 's/fullchain\.pem/cert.pem/g; s/privkey\.pem/key.pem/g'
			;;
		esac
	done
}

steps='check and unpack the archive
create the service user
create the directories
install the country database
install the server
install the transcoder
install the config file
install the TLS pair
install the unit
start the service
check that the server answers'
lines() { printf '%s\n' "$1" | sed 's/.*/soak: &: done/'; }

new_case
docs_install | docs_run v9.9.9 >"$T/docs"
deviate 0 <"$T/docs" >"$T/wanted" 2>"$T/unused"
before=$(snapshot)
run_script install "$DATA"
want 'a fresh system' 0
same 'one line a step' "$OUT" "$(lines "$steps")"
same "the steps are the docs'" "$(trace)" "$(cat "$T/wanted")"
same 'every deviation is one' "$(cat "$T/unused")" '7~drop-start~curl -s -u <user>:<password> '

# The tutorial installs the programs with the same commands as the guide.
docs_steps getting-started/install.md 'Install a release archive' '' | sed -n 's/^sudo //p' |
	docs_run v9.9.9 >"$T/tutorial"
[ -s "$T/tutorial" ] || bad 'the tutorial has no command'
same 'the tutorial installs the same programs' "$(trace | grep -Fx -f "$T/tutorial")" "$(cat "$T/tutorial")"

# The comparison sees a change of a page: a new option, a new command.
seen() {
	if [ "$(cat "$T/changed")" != "$(trace)" ]; then
		ok "$1 on a page shows"
	else
		bad "$1 on a page is not seen"
	fi
}
sed 's/ --no-create-home/ --no-log-init&/' "$T/docs" | deviate 0 >"$T/changed" 2>/dev/null
seen 'a new option'
{
	cat "$T/docs"
	echo 'systemctl mask other'
} | deviate 0 >"$T/changed" 2>/dev/null
seen 'a new command'

unit=$ROOT/etc/systemd/system/openstreamer.service
drop=$(. "$HERE/lib.sh" && printf '%s\n' "$SOAK_DEVIATIONS" | sed -n 's/^[0-9]*~unit~//p')
if docs_unit | grep -Fqx -- "$drop"; then
	ok 'the page has the line that the unit leaves out'
else
	bad 'the unit deviation names no line of the page'
fi
same "the unit is the page's" "$(cat "$unit")" "$(docs_unit | grep -Fvx -- "$drop")"
if [ -e "$unit.d" ]; then
	bad 'a drop-in on the loopback address'
fi

modes() { (cd "$ROOT" && find "$@" -printf '%p %m\n' | sort); }
same 'the modes' "$(modes etc/openstreamer var/lib/openstreamer srv/media usr/local/bin/openstreamer \
	usr/local/lib/openstreamer/ostranscoder usr/local/lib/openstreamer/lib)" \
	'etc/openstreamer 750
etc/openstreamer/openstreamer.yaml 600
etc/openstreamer/tls 750
etc/openstreamer/tls/cert.pem 644
etc/openstreamer/tls/key.pem 600
srv/media 750
usr/local/bin/openstreamer 755
usr/local/lib/openstreamer/lib 755
usr/local/lib/openstreamer/lib/libavcodec.so.62 777
usr/local/lib/openstreamer/lib/libavcodec.so.62.v9.9.9 644
usr/local/lib/openstreamer/ostranscoder 755
var/lib/openstreamer 750
var/lib/openstreamer/assets 750
var/lib/openstreamer/geoip 750
var/lib/openstreamer/geoip/country.mmdb 640
var/lib/openstreamer/webhooks 750'
for pair in 'openstreamer.yaml etc/openstreamer/openstreamer.yaml' 'tls/cert.pem etc/openstreamer/tls/cert.pem' \
	'tls/key.pem etc/openstreamer/tls/key.pem' 'geoip/country.mmdb var/lib/openstreamer/geoip/country.mmdb'; do
	cmp -s "$DATA/${pair% *}" "$ROOT/${pair#* }" || bad "${pair#* } is not the data directory's"
done
same 'the link' "$(readlink "$ROOT/usr/local/bin/ostranscoder")" /usr/local/lib/openstreamer/ostranscoder
same 'the new build was started' "$(cat "$S/starts")" v9.9.9

# What was there is as it was.
printf '%s\n' "$before" >"$T/before"
snapshot >"$T/after"
same 'nothing else changed' "$(grep -Fxc -f "$T/before" "$T/after")" "$(wc -l <"$T/before" | tr -d ' ')"

# A root whose umask is narrow installs programs that the service can read.
new_case
umask 077
run_script install "$DATA"
umask 022
want 'a narrow umask' 0
same 'a narrow umask: the modes' "$(modes usr/local/lib/openstreamer/LICENSE usr/local/lib/openstreamer/LICENSE-ffmpeg)" \
	'usr/local/lib/openstreamer/LICENSE 644
usr/local/lib/openstreamer/LICENSE-ffmpeg 755
usr/local/lib/openstreamer/LICENSE-ffmpeg/GPL 644'

new_case 172.17.0.1:28081
docs_install | docs_run v9.9.9 | deviate 1 >"$T/wanted" 2>/dev/null
run_script install "$DATA"
want 'the API on another address' 0
same 'the drop-in is added' "$(trace)" "$(cat "$T/wanted")"
same 'the drop-in waits for Docker' "$(cat "$ROOT/etc/systemd/system/openstreamer.service.d/soak-docker.conf")" \
	'[Unit]
After=docker.service
Wants=docker.service'

new_case 127.0.0.1:28081 1
run_script install "$DATA"
want 'NVENC idle' 0

# refused NAME TEXT: install.sh refuses, and the system is as it was.
refused() {
	before=$(snapshot)
	was=$(cat "$S/users")
	run_script install "$DATA"
	want "$1" 1 "$2"
	if trace | grep -v '^(in its own directory) tar ' >"$T/ran-too"; then
		bad "$1: it ran$nl$(cat "$T/ran-too")"
	fi
	[ "$before" = "$(snapshot)" ] || bad "$1: the system changed"
	[ "$was" = "$(cat "$S/users")" ] || bad "$1: the users changed"
}

new_case
echo 1000 >"$S/uid"
refused 'not root' 'run this as root'

for busy in 1 2 '[N/A]' ''; do
	new_case 127.0.0.1:28081 1
	printf '%s\n' "$busy" >"$S/nvenc"
	refused "NVENC prints [$busy]" 'NVENC is in use'
done

new_case
echo tampered >>"$DATA/release/open-streamer-v9.9.9-linux-amd64.tar.gz"
refused 'another archive' "the archive's SHA-256 is not the one of plan.env"

new_case
rm "${DATA:?}/release/open-streamer-v9.9.9-linux-amd64.tar.gz"
refused 'no archive' 'the archive is missing'

for target in usr/local/bin/openstreamer usr/local/bin/ostranscoder usr/local/lib/openstreamer etc/openstreamer \
	var/lib/openstreamer srv/media etc/systemd/system/openstreamer.service \
	etc/systemd/system/openstreamer.service.d; do
	new_case
	mkdir "$ROOT/$target"
	refused "$target exists" 'a part of the install layout exists'
done
new_case
ln -s nowhere "$ROOT/usr/local/bin/ostranscoder"
refused 'a dangling link' 'a part of the install layout exists'

new_case
echo 'openstreamer:x:990:990::/nonexistent:/bin/sh' >>"$S/users"
refused 'the user exists' 'the user openstreamer exists'

for file in openstreamer.yaml tls/cert.pem tls/key.pem geoip/country.mmdb; do
	new_case
	rm "${DATA:?}/${file:?}"
	refused "no $file" 'a file that ossoak init writes is missing'
done

new_case
mv "$DATA/plan.env" "$DATA/other.env"
run_script install "$DATA"
case $CODE:$ERR in
1:*'plan.env is missing'*) ok 'no plan.env' ;;
*) bad "no plan.env: exit $CODE" ;;
esac
for row in 'version||no single version' 'version|v1/2|not a version' 'nvenc|2|neither 0 nor 1' \
	"archive|../x.tar.gz|not its version's" "archive|open-streamer-v9.9.8-linux-amd64.tar.gz|not its version's" \
	'archive_sha256|0123|not a SHA-256' 'api|localhost|not an address and a port' \
	'api|127.0.0.1:28081/x|not an address and a port'; do
	new_case
	key=${row%%|*}
	row=${row#*|}
	set_plan "$key" "${row%%|*}"
	refused "plan.env: $key is [${row%%|*}]" "${row#*|}"
done
new_case
echo 'nvenc=1' >>"$DATA/plan.env"
refused 'plan.env: a key twice' 'no single nvenc'

# plan.env is read, never run.
new_case
echo "touch=\$(touch '$T/ran')" >>"$DATA/plan.env"
run_script install "$DATA"
want 'plan.env is not sourced' 0

# A failure halfway names the way back, and the server that never answers is
# one.
new_case
: >"$S/unhealthy"
run_script install "$DATA"
want 'the server does not answer' 1 'uninstall.sh with --yes removes'
same 'it waits 30 s' "$(wc -l <"$S/naps" | tr -d ' ')" 29

for args in '' '-x' 'a b'; do
	# shellcheck disable=SC2086 # the row's arguments
	run_script install $args
	if [ "$CODE" = 2 ]; then
		ok "usage: [$args]"
	else
		bad "usage: [$args]: exit $CODE"
	fi
done

finish
