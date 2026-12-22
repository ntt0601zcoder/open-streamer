# scripts/soak/lib.sh: what the soak's root scripts share. Sourced by
# install.sh, upgrade.sh and uninstall.sh; sourcing it runs nothing but the
# settings below, and it needs no argument.
#
# The scripts follow docs/getting-started/install.md,
# docs/how-to/run-as-a-service.md, docs/how-to/enable-tls.md and
# docs/how-to/upgrade.md command by command; SOAK_DEVIATIONS lists every
# difference. They never print a path or a value, and never show another
# program's own text, which can hold one.
#
#   usage_error TEXT     prints TEXT on stderr and exits 2
#   fail TEXT            prints "soak: TEXT", and hint when it is set, on
#                        stderr and exits 1
#   doing TEXT           names the step that begins
#   run CMD...           runs CMD, silent; when it fails, so does the step
#   did                  prints the step's one line
#   need_root            refuses any user but root
#   make_work            work: a fresh directory of mktemp's, removed on exit
#   read_plan DIR        plan_version, plan_nvenc, plan_archive, plan_sha256
#                        and plan_api from DIR/plan.env, read with sed and
#                        never sourced; each key once, and not empty
#   check_plan           refuses values of another form
#   scan_list_ok FILE    status 0 when FILE has a line and no empty one: an
#                        empty pattern of grep -F -f matches every line
#   soak_user            status 0 when the user openstreamer is the soak's
#   nvenc_idle           status 0 when plan_nvenc is 0, or no session is open
#   unpack DIR           unpacks the archive of DIR/release into work, once
#                        its SHA-256 is plan_sha256's, and goes into the
#                        directory it makes
#   check_health         asks for the server's health check up to 30 times, a
#                        second apart, and waits at most 2 s for each answer
#   need_du              refuses a du without -b
#   gone_only FILE       status 0 when FILE, the errors of a read of a live
#                        tree, says only that things are gone
#   bytes CMD...         the sum of the sizes that CMD, a du or a find that
#                        runs it, prints
#   count_matches files LIST DIR...
#                        the count of files below DIR holding a line of LIST
#   count_matches lines LIST
#                        the count of stdin's lines holding a line of LIST

LC_ALL=C
export LC_ALL
# The service user reads what root installs, whatever root's own umask is.
umask 022

# OSSOAK_ROOT is empty but in the tests, which install into a directory.
root=${OSSOAK_ROOT-}
bin=$root/usr/local/bin/openstreamer
bundle=$root/usr/local/lib/openstreamer
link=$root/usr/local/bin/ostranscoder
etc=$root/etc/openstreamer
state=$root/var/lib/openstreamer
media=$root/srv/media
unit=$root/etc/systemd/system/openstreamer.service
dropin_dir=$root/etc/systemd/system/openstreamer.service.d
dropin=$dropin_dir/soak-docker.conf
soak_comment='osv2 soak'

# Every difference between the scripts and the docs' commands, one a line,
# as NUMBER~VERB~TEXT[~TEXT]; install.test.sh and upgrade.test.sh apply them
# to the pages' commands and allow no other. The verbs:
#   drop~A         the docs' command A is not run
#   swap~A~B       B is run in the place of A
#   after~A~B      B is run after A
#   docker~A~B     as after, only when the API is not on 127.0.0.1:28081
#   unit~A         the unit has no line A
# 1: a program that root installs is not run by root: ossoak release ran it
#    as the user. 2: uninstall.sh knows the soak's user by its comment.
# 3: every port of the soak is high. 4: Docker's bridge address exists only
# once Docker runs. 5: the archive is unpacked in a directory of the
# script's own. 6: the directories that the soak's config names, and its
# country database, without which a policy by country refuses every viewer.
# 7: the state before an upgrade is read with a user's password, which no
# root script has: the soak's own ledger holds that state. 8: ossoak release
# downloaded the archive as the user, and the script checks it against
# plan.env's SHA-256. 9: the TLS pair has the names that ossoak init gives it.
# shellcheck disable=SC2034 # the tests read it
SOAK_DEVIATIONS='1~drop~openstreamer -version
1~drop~ostranscoder -version
2~swap~useradd --system --user-group --home-dir /var/lib/openstreamer --no-create-home openstreamer~useradd --system --user-group --home-dir /var/lib/openstreamer --no-create-home --comment "osv2 soak" openstreamer
3~unit~AmbientCapabilities=CAP_NET_BIND_SERVICE
4~docker~install -m 0644 openstreamer.service /etc/systemd/system/openstreamer.service~install -d -m 0755 /etc/systemd/system/openstreamer.service.d
4~docker~install -d -m 0755 /etc/systemd/system/openstreamer.service.d~install -m 0644 soak-docker.conf /etc/systemd/system/openstreamer.service.d/soak-docker.conf
5~swap~tar -xzf open-streamer-<version>-linux-<arch>.tar.gz~(in its own directory) tar -xzf open-streamer-<version>-linux-<arch>.tar.gz
5~drop~cd open-streamer-<version>-linux-<arch>
6~after~install -d -o openstreamer -g openstreamer -m 0750 /var/lib/openstreamer /srv/media~install -d -o openstreamer -g openstreamer -m 0750 /var/lib/openstreamer/assets /var/lib/openstreamer/webhooks /var/lib/openstreamer/geoip
6~after~install -d -o openstreamer -g openstreamer -m 0750 /var/lib/openstreamer/assets /var/lib/openstreamer/webhooks /var/lib/openstreamer/geoip~install -o openstreamer -g openstreamer -m 0640 geoip/country.mmdb /var/lib/openstreamer/geoip/country.mmdb
7~drop~curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/status | jq -r '\''.streams[] | "\(.name) \(.state)"'\'' > before.txt
8~drop~curl -fsSLO https://github.com/ntt0601zcoder/open-streamer/releases/download/<version>/open-streamer-<version>-linux-<arch>.tar.gz
8~drop~curl -fsSLO https://github.com/ntt0601zcoder/open-streamer/releases/download/<version>/SHA256SUMS
8~drop~sha256sum -c --ignore-missing SHA256SUMS
9~swap~install -o openstreamer -g openstreamer -m 0644 fullchain.pem /etc/openstreamer/tls/fullchain.pem~install -o openstreamer -g openstreamer -m 0644 cert.pem /etc/openstreamer/tls/cert.pem
9~swap~install -o openstreamer -g openstreamer -m 0600 privkey.pem /etc/openstreamer/tls/privkey.pem~install -o openstreamer -g openstreamer -m 0600 key.pem /etc/openstreamer/tls/key.pem'

hint=''
step=''
work=''

usage_error() {
	printf '%s\n' "$*" >&2
	exit 2
}

fail() {
	printf 'soak: %s\n' "$*" >&2
	[ -z "$hint" ] || printf 'soak: %s\n' "$hint" >&2
	exit 1
}

doing() { step=$*; }

run() {
	"$@" >/dev/null 2>&1 || fail "$step: failed with exit status $?"
}

did() { printf 'soak: %s: done\n' "$step"; }

need_root() {
	[ "$(id -u)" = 0 ] || fail 'run this as root'
}

make_work() {
	work=$(mktemp -d 2>/dev/null) || fail 'a temporary directory cannot be made'
	trap 'cd / && rm -rf -- "${work:?}"' EXIT
	trap 'exit 1' HUP INT TERM
}

# plan_value FILE KEY: the value of the one line KEY=value.
plan_value() {
	sed -n "s/^$2=//p" "$1" 2>/dev/null | awk '
		{ v = $0 }
		END { if (NR != 1 || v == "") exit 1; print v }'
}

read_plan() {
	[ -f "$1/plan.env" ] && [ -r "$1/plan.env" ] || fail 'plan.env is missing from the data directory'
	plan_version=$(plan_value "$1/plan.env" version) || fail 'plan.env has no single version'
	plan_nvenc=$(plan_value "$1/plan.env" nvenc) || fail 'plan.env has no single nvenc'
	plan_archive=$(plan_value "$1/plan.env" archive) || fail 'plan.env has no single archive'
	plan_sha256=$(plan_value "$1/plan.env" archive_sha256) || fail 'plan.env has no single archive_sha256'
	plan_api=$(plan_value "$1/plan.env" api) || fail 'plan.env has no single api'
}

check_plan() {
	case $plan_version in
	*[!A-Za-z0-9.+-]*) fail 'the version of plan.env is not a version' ;;
	v[0-9]*) ;;
	*) fail 'the version of plan.env is not a version' ;;
	esac
	case $plan_nvenc in
	0 | 1) ;;
	*) fail 'nvenc in plan.env is neither 0 nor 1' ;;
	esac
	case $plan_archive in
	"open-streamer-$plan_version-linux-amd64.tar.gz" | "open-streamer-$plan_version-linux-arm64.tar.gz") ;;
	*) fail "the archive of plan.env is not its version's Linux archive" ;;
	esac
	case $plan_sha256 in
	*[!0-9a-f]*) fail 'archive_sha256 in plan.env is not a SHA-256' ;;
	esac
	[ "${#plan_sha256}" -eq 64 ] || fail 'archive_sha256 in plan.env is not a SHA-256'
	case $plan_api in
	*[!][0-9A-Fa-f.:]*) fail 'api in plan.env is not an address and a port' ;;
	?*:[0-9]*) ;;
	*) fail 'api in plan.env is not an address and a port' ;;
	esac
}

scan_list_ok() {
	[ -f "$1" ] && [ -r "$1" ] && [ -s "$1" ] || return 1
	if grep -q '^$' "$1" 2>/dev/null; then
		return 1
	fi
}

soak_user() {
	[ "$(getent passwd openstreamer 2>/dev/null | cut -d: -f5)" = "$soak_comment" ]
}

nvenc_idle() {
	[ "$plan_nvenc" = 0 ] ||
		[ "$(nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader 2>/dev/null)" = 0 ]
}

# The copy is what is checked and unpacked: the data directory is a user's,
# who could change the file between the two.
unpack() {
	doing 'check and unpack the archive'
	[ -f "$1/release/$plan_archive" ] || fail 'the archive is missing from the data directory'
	cat <"$1/release/$plan_archive" >"$work/$plan_archive" 2>/dev/null || fail 'the archive cannot be read'
	[ "$(sha256sum <"$work/$plan_archive" 2>/dev/null | cut -c1-64)" = "$plan_sha256" ] ||
		fail "the archive's SHA-256 is not the one of plan.env"
	cd "$work"
	run tar -xzf "$plan_archive"
	cd "$work/${plan_archive%.tar.gz}" 2>/dev/null || fail 'the archive does not hold its own directory'
	if [ ! -f openstreamer ] || [ ! -f ostranscoder ] || [ ! -d lib ]; then
		fail 'the archive does not hold the server, the transcoder and its libraries'
	fi
	did
}

# The service must be active too: another server could answer on the port
# while the unit starts again and again.
check_health() {
	doing 'check that the server answers'
	tries=0
	until [ "$(curl -s --noproxy '*' --max-time 2 "http://$plan_api/healthz" 2>/dev/null)" = '{"status":"ok"}' ] &&
		systemctl is-active --quiet openstreamer >/dev/null 2>&1; do
		tries=$((tries + 1))
		[ "$tries" -lt 30 ] || fail 'the server does not answer its health check: read its journal'
		sleep 1
	done
	did
}

need_du() {
	du -sb "$work" >/dev/null 2>&1 || fail 'du has no -b here, so no size can be read'
}

gone_only() {
	[ -s "$1" ] && ! grep -qv 'No such file or directory\( (os error 2)\)\{0,1\}$' "$1"
}

# A live server rotates its recordings and its webhook files under these two
# reads, so a file that is gone by the time it is read is no error: it holds
# nothing. Any other error is one.
bytes() {
	if "$@" >"$work/out" 2>"$work/err" || gone_only "$work/err"; then
		awk '{ sum += $1 } END { printf "%.0f\n", sum }' "$work/out"
	else
		return 1
	fi
}

# grep exits 1 when nothing matches, which is a count of 0, and 2 or more on
# an error. Only below a directory may a file be gone: LIST must not change
# under the read, so uninstall.sh gives a copy of its own.
count_matches() {
	what=$1
	list=$2
	shift 2
	case $what in
	files) set -- -rlF -f "$list" -- "$@" ;;
	lines) set -- -cF -f "$list" ;;
	esac
	if grep "$@" >"$work/out" 2>"$work/err"; then
		:
	elif [ "$?" -ne 1 ]; then
		[ "$what" = files ] && gone_only "$work/err" || return 1
	fi
	case $what in
	files) awk 'END { print NR }' "$work/out" ;;
	lines) cat "$work/out" ;;
	esac
}
