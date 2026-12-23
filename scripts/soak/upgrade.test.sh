#!/bin/sh
# Tests scripts/soak/upgrade.sh against a fake root and shims (testlib.sh):
# its steps are the commands of docs/how-to/upgrade.md but for
# SOAK_DEVIATIONS, and the old build runs again when NVENC stays busy.
#
# usage: sh scripts/soak/upgrade.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

docs_upgrade() {
	docs_archive
	docs_steps how-to/upgrade.md Steps ''
}

# upgradable [NVENC]: v9.9.9, with a licence that v9.9.10 has no more, is
# installed, and plan.env names v9.9.10.
upgradable() { prepared old_build "${1-0}"; }
old_build() {
	new_case 127.0.0.1:28081 "$1"
	release v9.9.9 LICENSE-old
	installed
	release v9.9.10 LICENSE-new
}

active() {
	if [ -e "$S/active" ]; then
		ok "$1: the service is active"
	else
		bad "$1: the service is stopped"
	fi
}

# A copy of a case is the case.
all() { (ROOT=$T/case && snapshot); }
upgradable
made=$(all)
echo changed >"$ROOT/usr/local/bin/openstreamer"
echo changed >"$S/users"
upgradable
same 'a prepared case is the one that was made' "$(all)" "$made"

docs_upgrade | docs_run v9.9.10 | deviate 0 >"$T/wanted" 2>"$T/unused"
same "the upgrade's own deviation is one" "$(grep '^7~' "$T/unused")" ''
seen 'a new command' how-to/upgrade.md '/^systemctl stop/{p;s/.*/other-tool/;}' docs_upgrade v9.9.10
seen 'another way to note the state' how-to/upgrade.md 's/^curl -s -u .* > before.txt/& 2>errors/' docs_upgrade v9.9.10
seen 'a new command after the unpack' getting-started/install.md '/^tar /{p;s/.*/other-tool/;}' docs_upgrade v9.9.10
run_script upgrade "$DATA"
want 'a new build' 0
same 'one line a step' "$OUT" 'soak: check and unpack the archive: done
soak: keep a copy of the config file: done
soak: stop the server: done
soak: replace the server: done
soak: replace the transcoder: done
soak: start the server: done
soak: check that the server answers: done'
same "the steps are the docs'" "$(trace)" "$(cat "$T/wanted")"
same 'the new build was started' "$(cat "$S/starts")" v9.9.10
files() { (cd "$1" && find LICENSE* lib -type f -o -type l | sort); }
same 'no file of the old bundle is left' "$(files "$ROOT/usr/local/lib/openstreamer")" \
	"$(files "$T/release/open-streamer-v9.9.10-linux-amd64")"
cmp -s "$ROOT/etc/openstreamer/openstreamer.yaml" "$ROOT/etc/openstreamer/openstreamer.yaml.before" ||
	bad 'no copy of the config'
same 'the mode of the copy' "$(stat -c %a "$ROOT/etc/openstreamer/openstreamer.yaml.before")" 600

# NVENC: the sessions end some seconds after the stop.
upgradable 1
printf '%s\n' 2 2 1 0 >"$S/nvenc"
run_script upgrade "$DATA"
want 'NVENC falls idle' 0
same 'it waited for it' "$(cat "$S/naps")" "1${nl}1${nl}1"
same 'and started the new build' "$(cat "$S/starts")" v9.9.10

upgradable 1
before=$(snapshot)
echo 1 >"$S/nvenc"
run_script upgrade "$DATA"
want 'NVENC stays busy' 1 'nothing was replaced'
same 'it waited 10 s' "$(wc -l <"$S/naps" | tr -d ' ')" 10
same 'the old build runs again' "$(cat "$S/starts")" v9.9.9
same 'nothing changed' "$(snapshot)" "$before"
active 'NVENC stays busy'

# refused NAME TEXT: upgrade.sh refuses before it stops the server.
refused() {
	before=$(snapshot)
	run_script upgrade "$DATA"
	want "$1" 1 "$2"
	slurp ran "$S/trace"
	case $nl$ran in
	*"$nl"systemctl*) bad "$1: it touched the service" ;;
	esac
	[ "$before" = "$(snapshot)" ] || bad "$1: the system changed"
	active "$1"
}

upgradable
echo 1000 >"$S/uid"
refused 'not root' 'run this as root'

upgradable
echo 'openstreamer:x:990:990::/var/lib/openstreamer:/usr/sbin/nologin' >"$S/users"
refused "another install's user" "not the soak's"

upgradable
echo tampered >>"$DATA/release/open-streamer-v9.9.10-linux-amd64.tar.gz"
refused 'another archive' "the archive's SHA-256 is not the one of plan.env"

upgradable
mv "$ROOT/etc/systemd/system/openstreamer.service" "$ROOT/tmp/"
refused 'no unit' 'not whole'

upgradable
: >"$S/unhealthy"
run_script upgrade "$DATA"
want 'the new build does not answer' 1 'does not answer its health check'

upgradable
: >"$S/foreign"
run_script upgrade "$DATA"
want 'another server answers' 1 'does not answer its health check'

run_script upgrade
same 'usage' "$CODE" 2

finish
