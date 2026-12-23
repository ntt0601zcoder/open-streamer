# scripts/soak/testlib.sh: the harness of the soak scripts' tests. Sourced by
# every scripts/soak/*.test.sh, run as `sh scripts/soak/NAME.test.sh`; it
# finds this directory through $0. Nothing here needs root or touches the
# system: the scripts install below a directory (OSSOAK_ROOT), and the
# programs that would change or ask the system are shims, first on PATH.
#
# Most of the time goes into starting programs, some milliseconds each and far
# more on a busy host. So what several cases begin with is made once and
# copied (prepared), and what the shell can do starts no program: neither in
# the helpers, which every case calls, nor in the shims, which the scripts
# call up to 30 times over.
#
#   T                a fresh temporary directory, removed on exit
#   ok NAME; bad NAME [DETAIL]; finish
#   new_case [API [NVENC]]
#                    a new empty system and data directory: ROOT, the fake
#                    root; DATA, the data directory, with v9.9.9's archive
#                    and a plan.env that names it (API 127.0.0.1:28081 and
#                    NVENC 0 when not given); S, the shims' state
#   prepared CMD ARGS...
#                    the case that CMD ARGS makes: made by it the first time,
#                    a copy of that afterwards. No argument holds a /
#   release V [LICENCE]
#                    puts V's archive into DATA/release and names it in
#                    plan.env; LICENCE is one more licence file of it, and
#                    stays in $T/release, where V's archive is unpacked
#   set_plan KEY VALUE
#                    changes one line of plan.env
#   slurp NAME FILE  sets the variable NAME to $(cat FILE)
#   run_script NAME ARGS...
#                    runs scripts/soak/NAME.sh; sets CODE, OUT and ERR
#   want NAME CODE [TEXT]
#                    ok when the exit code is CODE, ERR holds TEXT, neither
#                    output holds a path (but for a usage error's) or a
#                    secret, nothing is left in the temporary directory, and
#                    no program of the archive was run
#   quietly NAME ARGS...
#                    run_script, which must exit 0
#   installed        installs, and clears the trace
#   snapshot         every file, directory and link of ROOT but tmp: its
#                    mode, its target or its SHA-256
#   same NAME A B    ok when the texts A and B are equal
#   docs_steps PAGE HEADING SECTION
#                    the commands of the sh blocks of a "## HEADING" section
#                    (and of its "### SECTION", when that is not empty), the
#                    ones for a build from source left out; an ini block to
#                    be saved as a file is one install command
#   docs_archive     the commands of install.md that get an archive ready:
#                    its section's, but for the sudo ones, which install the
#                    programs and which install.test.sh compares
#   docs_unit        the ini block of run-as-a-service.md
#   docs_run V       stdin: commands of the docs; stdout: the lines that the
#                    trace of a script running them holds, for the archive of
#                    V and the present ROOT
#   deviate DOCKER   stdin: docs_run's lines; stdout: the same with
#                    SOAK_DEVIATIONS applied, its docker rows when DOCKER is
#                    1; stderr: the rows that found no line
#   seen NAME PAGE EXPR LIST V
#                    ok when the change that the sed EXPR makes to PAGE shows
#                    in what LIST, a function that prints the docs' commands,
#                    gives for V: it is no longer T/wanted. Called before the
#                    script runs, which changes what a docs' * stands for
#   trace            what the script ran and what changes a system, one
#                    command a line, in docs_run's form
#
# The shims, in S: users (passwd lines), uid (what id -u prints), nvenc (the
# session counts nvidia-smi prints, one a call, the last one again), journal
# and journal-fails, active (the service runs), unhealthy (its health check
# does not answer), foreign (another server answers it, and the service does
# not run), starts (the build of each start), trace, naps (the seconds of each
# sleep, which returns at once).

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd) || exit 1
DOCS=$HERE/../../docs
T=$(mktemp -d) || exit 1
if [ -z "$T" ] || [ ! -d "$T" ]; then
	exit 1
fi
trap 'cd / && rm -rf "${T:?}"' EXIT
trap 'exit 1' HUP INT TERM
LC_ALL=C
export LC_ALL
umask 022
failures=0
nl='
'

ok() { echo "ok   $*"; }
bad() {
	echo "FAIL $*" >&2
	failures=$((failures + 1))
}
finish() {
	if [ "$failures" -ne 0 ]; then
		echo "$(basename -- "$0"): $failures failed" >&2
		exit 1
	fi
	echo "$(basename -- "$0"): all passed"
}

# The canary of scan.list, and a second line of it.
CANARY=soakcanary-0123456789abcdef
SECRET=not-a-real-secret-0001

mkdir "$T/bin" "$T/made" "$T/release"

slurp() {
	text=''
	while IFS= read -r line || [ -n "$line" ]; do
		text=$text$line$nl
	done <"$2"
	while [ "$text" != "${text%"$nl"}" ]; do
		text=${text%"$nl"}
	done
	eval "$1=\$text"
}

# record NAME ARGS...: one line of the trace. A path loses the fake root, the
# data directory or the script's own directory; a word with a space is
# quoted.
cat >"$T/shimlib" <<'SHIM'
record() {
	line=$1
	shift
	case $line:$PWD in
	tar:"$TMPDIR"/*) line="(in its own directory) tar" ;;
	esac
	for a; do
		a=${a#"$OSSOAK_ROOT"}
		a=${a#"$DATA/tls/"}
		a=${a#"$DATA/"}
		case $a in
		"$TMPDIR"/*/*) a=${a#"$TMPDIR"/*/} ;;
		"$TMPDIR"/*) a='<work>' ;;
		*' '*) a="\"$a\"" ;;
		esac
		line="$line $a"
	done
	printf '%s\n' "$line" >>"$S/trace"
}
SHIM

# shim NAME: stdin is its body, after record is defined; $real is the
# program it stands for, when this host has one.
shim() {
	{
		echo '#!/bin/sh'
		printf "real='%s'\n" "$(command -v "$1" || :)"
		printf ". '%s'\n" "$T/shimlib"
		while IFS= read -r line; do
			printf '%s\n' "$line"
		done
	} >"$T/bin/$1"
	[ -x "$T/bin/$1" ] || chmod 755 "$T/bin/$1"
}

# One chmod for all of them: writing a file keeps its mode.
(
	cd "$T/bin"
	shims='cp ln rm rmdir tar mv mkdir chmod chown install useradd userdel getent id systemctl curl nvidia-smi
		journalctl sleep'
	for name in $shims; do
		: >"$name"
	done
	# shellcheck disable=SC2086 # the names
	chmod 755 $shims
)

for name in cp ln rm rmdir tar mv mkdir chmod; do
	shim "$name" <<SHIM
record $name "\$@"
exec "\$real" "\$@"
SHIM
done

shim chown <<'SHIM'
record chown "$@"
SHIM

# The owner that is asked for is this user, so that the real install reads
# the options too.
myuid=$(id -u)
mygid=$(id -g)
shim install <<SHIM
record install "\$@"
for a; do
	shift
	case \$prev:\$a in
	-o:openstreamer) a=$myuid ;;
	-g:openstreamer) a=$mygid ;;
	esac
	prev=\$a
	set -- "\$@" "\$a"
done
exec "\$real" "\$@"
SHIM

shim useradd <<'SHIM'
record useradd "$@"
comment=''
while [ "$#" -gt 1 ]; do
	case $1 in
	--comment) comment=$2 ;;
	--home-dir) home=$2 ;;
	esac
	shift
done
echo "$1:x:990:990:$comment:$home:/usr/sbin/nologin" >>"$S/users"
SHIM

shim userdel <<'SHIM'
record userdel "$@"
left=''
while IFS= read -r line; do
	case $line in
	"$1":*) ;;
	*)
		left="$left$line
"
		;;
	esac
done <"$S/users"
printf '%s' "$left" >"$S/users"
SHIM

shim getent <<'SHIM'
[ "$1" = passwd ] || exit 3
code=2
while IFS= read -r line; do
	case $line in
	"$2":*)
		printf '%s\n' "$line"
		code=0
		;;
	esac
done <"$S/users"
exit "$code"
SHIM

shim id <<'SHIM'
[ "$*" = -u ] || exit 1
IFS= read -r uid <"$S/uid"
printf '%s\n' "$uid"
SHIM

shim systemctl <<'SHIM'
case $* in
'is-active --quiet openstreamer')
	[ -e "$S/active" ] && [ ! -e "$S/foreign" ]
	exit
	;;
esac
record systemctl "$@"
case $* in
daemon-reload) ;;
'enable --now openstreamer' | 'start openstreamer')
	[ -f "$OSSOAK_ROOT/etc/systemd/system/openstreamer.service" ] || exit 5
	while IFS= read -r line; do
		case $line in
		'# build '*) printf '%s\n' "${line#'# build '}" >>"$S/starts" ;;
		esac
	done <"$OSSOAK_ROOT/usr/local/bin/openstreamer"
	: >"$S/active"
	;;
'stop openstreamer' | 'disable --now openstreamer') "$rm_real" -f "$S/active" ;;
*) exit 1 ;;
esac
SHIM

shim curl <<'SHIM'
for a; do last=$a; done
api=''
while IFS= read -r line; do
	case $line in
	api=*) api=${line#api=} ;;
	esac
done <"$DATA/plan.env"
[ "$last" = "http://$api/healthz" ] || exit 3
[ -e "$S/active" ] && [ ! -e "$S/unhealthy" ] || exit 7
echo '{"status":"ok"}'
SHIM

shim nvidia-smi <<'SHIM'
[ "$*" = '--query-gpu=encoder.stats.sessionCount --format=csv,noheader' ] || exit 2
rest=''
{
	IFS= read -r first
	while IFS= read -r line; do
		rest="$rest$line
"
	done
} <"$S/nvenc"
printf '%s\n' "$first"
[ -z "$rest" ] || printf '%s' "$rest" >"$S/nvenc"
SHIM

shim journalctl <<'SHIM'
[ "$*" = '-u openstreamer -o cat' ] || exit 2
cat "$S/journal"
[ ! -e "$S/journal-fails" ]
SHIM

shim sleep <<'SHIM'
echo "$1" >>"$S/naps"
SHIM

rm_real=$(command -v rm)
export rm_real

prepared() {
	if [ -d "$T/made/$*" ]; then
		rm -rf "${T:?}/case"
		cp -a "$T/made/$*" "$T/case"
		return
	fi
	"$@"
	cp -a "$T/case" "$T/made/$*"
}

new_case() {
	ROOT=$T/case/root
	DATA="$T/case/so ak"
	S=$T/case/state
	prepared empty_system
	set_plan nvenc "${2-0}"
	set_plan api "${1-127.0.0.1:28081}"
}

empty_system() {
	rm -rf "${T:?}/case"
	mkdir -p "$ROOT/etc/systemd/system" "$ROOT/usr/local/bin" "$ROOT/usr/local/lib" "$ROOT/srv" \
		"$ROOT/var/lib/other" "$ROOT/tmp" "$DATA/release" "$DATA/tls" "$DATA/geoip" "$S" "$T/case/tmp"
	# What another hand put on the system, which every script must leave.
	echo "$CANARY" >"$ROOT/var/lib/other/file"
	echo other >"$ROOT/usr/local/bin/other"
	echo other >"$ROOT/etc/systemd/system/other.service"
	echo "config $CANARY" >"$DATA/openstreamer.yaml"
	echo cert >"$DATA/tls/cert.pem"
	echo "key $SECRET" >"$DATA/tls/key.pem"
	echo ca >"$DATA/tls/ca.pem"
	echo country >"$DATA/geoip/country.mmdb"
	printf '%s\n%s\n' "$CANARY" "$SECRET" >"$DATA/scan.list"
	chmod 600 "$DATA/openstreamer.yaml" "$DATA/tls/key.pem" "$DATA/geoip/country.mmdb" "$DATA/scan.list"
	printf 'version=\nnvenc=\narchive=\narchive_sha256=\napi=\n' >"$DATA/plan.env"
	release v9.9.9
	echo 0 >"$S/uid"
	echo 0 >"$S/nvenc"
	echo 'root:x:0:0:root:/root:/bin/sh' >"$S/users"
	echo 'http 127.0.0.1:28080' >"$S/journal"
	: >"$S/trace"
	: >"$S/starts"
	: >"$S/naps"
}

release() {
	name=open-streamer-$1-linux-amd64
	top=$T/release/$name
	mkdir -p "$top/lib" "$top/LICENSE-ffmpeg" "$top/LICENSE-go/go"
	for p in openstreamer ostranscoder; do
		printf '#!/bin/sh\n# build %s\necho ran >>"%s/ran"\n' "$1" "$T" >"$top/$p"
	done
	chmod 755 "$top/openstreamer" "$top/ostranscoder"
	echo "library $1" >"$top/lib/libavcodec.so.62.$1"
	ln -sf "libavcodec.so.62.$1" "$top/lib/libavcodec.so.62"
	for p in LICENSE LICENSE-dejavu LICENSE-ffmpeg/GPL LICENSE-go/go/LICENSE ${2+"$2"} openstreamer.example.yaml; do
		echo licence >"$top/$p"
	done
	tar -C "$T/release" -czf "$DATA/release/$name.tar.gz" "$name"
	set_plan version "$1"
	set_plan archive "$name.tar.gz"
	set_plan archive_sha256 "$(sha256sum <"$DATA/release/$name.tar.gz" | cut -c1-64)"
}

set_plan() {
	text=''
	while IFS= read -r line; do
		case $line in
		"$1"=*) line=$1=$2 ;;
		esac
		text=$text$line$nl
	done <"$DATA/plan.env"
	printf '%s' "$text" >"$DATA/plan.env"
}

run_script() {
	script=$1
	shift
	if PATH="$T/bin:$PATH" OSSOAK_ROOT="$ROOT" DATA="$DATA" S="$S" TMPDIR="$T/case/tmp" \
		sh "$HERE/$script.sh" "$@" >"$T/out" 2>"$T/err" </dev/null; then
		CODE=0
	else
		CODE=$?
	fi
	slurp OUT "$T/out"
	slurp ERR "$T/err"
}

want() {
	what=$1
	if [ "$CODE" != "$2" ]; then
		bad "$what: exit $CODE, not $2$nl$OUT$nl$ERR"
		return
	fi
	case $ERR in
	*"${3-}"*) ;;
	*)
		bad "$what: stderr does not hold [$3]$nl$ERR"
		return
		;;
	esac
	sum=''
	while IFS= read -r line; do
		case $line in
		archive_sha256=*) sum=${line#archive_sha256=} ;;
		esac
	done <"$DATA/plan.env"
	case $CODE:$OUT$ERR in
	2:usage*) ;;
	*/* | *"$CANARY"* | *"$SECRET"* | *"$sum"*)
		bad "$what: the output holds a path or a value$nl$OUT$nl$ERR"
		return
		;;
	esac
	for left in "$T/case/tmp"/*; do
		if [ -e "$left" ] || [ -L "$left" ]; then
			bad "$what: the script left its temporary directory"
			return
		fi
	done
	if [ -e "$T/ran" ]; then
		bad "$what: a program of the archive was run"
		return
	fi
	ok "$what"
}

quietly() {
	run_script "$@"
	[ "$CODE" = 0 ] || bad "$1.sh: exit $CODE$nl$ERR"
}

installed() {
	quietly install "$DATA"
	: >"$S/trace"
	: >"$S/starts"
	: >"$S/naps"
}

snapshot() {
	(
		cd "$ROOT"
		# GNU find writes out what it has printed before it runs a program.
		find . -path ./tmp -prune -o -printf '%P %y %m %l\n' -type f -exec sha256sum {} + | sort
	)
}

same() {
	if [ "$2" = "$3" ]; then
		ok "$1"
	else
		printf '%s\n' "$2" >"$T/a"
		printf '%s\n' "$3" >"$T/b"
		bad "$1$nl$(diff "$T/a" "$T/b" || :)"
	fi
}

# lead is the last line of prose before a block: it says whether the block is
# for a build from source, or the name of the file to save.
docs_steps() {
	awk -v heading="## $2" -v section="${3:+### $3}" '
		/^```/ {
			fence = !fence
			info = fence ? substr($0, 4) : ""
			if (info == "ini" && on && lead ~ /^Save this as `[^`]*`:$/) {
				split(lead, part, "`")
				file = part[2]
				sub(/.*\//, "", file)
				print "install -m 0644 " file " " part[2]
			}
			next
		}
		fence {
			if (info == "sh" && on && lead !~ /(From|In) a build/) print
			next
		}
		/^## / { on = in_heading = ($0 == heading); if (section != "") on = 0 }
		/^### / && section != "" { on = in_heading && ($0 == section) }
		NF { lead = $0 }
	' "$DOCS/$1"
}

docs_archive() {
	docs_steps getting-started/install.md 'Install a release archive' '' | grep -v '^sudo '
}

docs_unit() {
	awk '/^```ini/ { on = 1; next } /^```/ { on = 0 } on' "$DOCS/how-to/run-as-a-service.md"
}

docs_run() {
	cd "$T/release/open-streamer-$1-linux-amd64"
	while IFS= read -r command; do
		case $command in
		*\**) ;;
		*)
			printf '%s\n' "$command"
			continue
			;;
		esac
		set -f
		# shellcheck disable=SC2086 # split into words, as sh splits it
		set -- $command
		set +f
		line=''
		for word; do
			case $word in
			/*\**)
				for f in "$ROOT"$word; do
					line="$line ${f#"$ROOT"}"
				done
				;;
			*\**)
				for f in $word; do
					line="$line $f"
				done
				;;
			*) line="$line $word" ;;
			esac
		done
		printf '%s\n' "${line# }"
	done
	cd "$T"
}

(
	. "$HERE/lib.sh"
	printf '%s\n' "$SOAK_DEVIATIONS"
) >"$T/deviations"

deviate() {
	awk -F '~' -v docker="$1" '
		NR == FNR { row[++rows] = $0; next }
		{ line[++lines] = $0 }
		END {
			for (r = 1; r <= rows; r++) {
				split(row[r], f, "~")
				if (f[2] == "unit" || f[2] == "docker" && !docker) continue
				hit = 0
				n = 0
				for (i = 1; i <= lines; i++) {
					if (line[i] != f[3]) { out[++n] = line[i]; continue }
					hit = 1
					if (f[2] == "swap") out[++n] = f[4]
					if (f[2] == "after" || f[2] == "docker") { out[++n] = line[i]; out[++n] = f[4] }
				}
				lines = n
				for (i = 1; i <= n; i++) line[i] = out[i]
				if (!hit) print row[r] > "/dev/stderr"
			}
			for (i = 1; i <= lines; i++) print line[i]
		}' "$T/deviations" -
}

seen() {
	if [ ! -d "$T/pages" ]; then
		mkdir "$T/pages"
		cp -R "$DOCS/getting-started" "$DOCS/how-to" "$T/pages/"
	fi
	sed "$3" "$DOCS/$2" >"$T/pages/$2"
	if cmp -s "$DOCS/$2" "$T/pages/$2"; then
		bad "$1: the page has no such line"
		return
	fi
	(
		DOCS=$T/pages
		"$4" | docs_run "$5" | deviate 0 2>/dev/null
	) >"$T/changed"
	if cmp -s "$T/wanted" "$T/changed"; then
		bad "$1 on a page is not seen"
	else
		ok "$1 on a page shows"
	fi
	cp "$DOCS/$2" "$T/pages/$2"
}

trace() {
	grep -v '^rm .*<work>$' "$S/trace" | sed '/ tar /{
		s/v9\.9\.[0-9]*/<version>/g
		s/amd64/<arch>/g
	}'
}
