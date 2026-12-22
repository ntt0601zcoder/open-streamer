# scripts/soak/testlib.sh: the harness of the soak scripts' tests. Sourced by
# every scripts/soak/*.test.sh, run as `sh scripts/soak/NAME.test.sh`; it
# finds this directory through $0. Nothing here needs root or touches the
# system: the scripts install below a directory (OSSOAK_ROOT), and the
# programs that would change or ask the system are shims, first on PATH.
#
#   T                a fresh temporary directory, removed on exit
#   ok NAME; bad NAME [DETAIL]; finish
#   new_case [API [NVENC]]
#                    a new empty system and data directory: ROOT, the fake
#                    root; DATA, the data directory, with v9.9.9's archive
#                    and a plan.env that names it (API 127.0.0.1:28081 and
#                    NVENC 0 when not given); S, the shims' state
#   release V [LICENCE]
#                    puts V's archive into DATA/release and names it in
#                    plan.env; LICENCE is one more licence file of it
#   set_plan KEY VALUE
#                    changes one line of plan.env
#   run_script NAME ARGS...
#                    runs scripts/soak/NAME.sh; sets CODE, OUT and ERR
#   want NAME CODE [TEXT]
#                    ok when the exit code is CODE, ERR holds TEXT, and
#                    neither output holds a path or a secret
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
# not run), starts (the build of each start), trace, naps.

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

mkdir "$T/bin"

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
		cat
	} >"$T/bin/$1"
	chmod 755 "$T/bin/$1"
}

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
grep -v "^$1:" "$S/users" >"$S/users.new"
cat "$S/users.new" >"$S/users"
SHIM

shim getent <<'SHIM'
[ "$1" = passwd ] || exit 3
grep "^$2:" "$S/users" || exit 2
SHIM

shim id <<'SHIM'
[ "$*" = -u ] || exit 1
cat "$S/uid"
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
	sed -n 's/^# build //p' "$OSSOAK_ROOT/usr/local/bin/openstreamer" >>"$S/starts"
	: >"$S/active"
	;;
'stop openstreamer' | 'disable --now openstreamer') "$rm_real" -f "$S/active" ;;
*) exit 1 ;;
esac
SHIM

shim curl <<'SHIM'
for a; do last=$a; done
[ "$last" = "http://$(sed -n 's/^api=//p' "$DATA/plan.env")/healthz" ] || exit 3
[ -e "$S/active" ] && [ ! -e "$S/unhealthy" ] || exit 7
echo '{"status":"ok"}'
SHIM

shim nvidia-smi <<'SHIM'
[ "$*" = '--query-gpu=encoder.stats.sessionCount --format=csv,noheader' ] || exit 2
head -n 1 "$S/nvenc"
if [ "$(wc -l <"$S/nvenc")" -gt 1 ]; then
	sed 1d "$S/nvenc" >"$S/nvenc.new"
	cat "$S/nvenc.new" >"$S/nvenc"
fi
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

new_case() {
	rm -rf "${T:?}/case"
	ROOT=$T/case/root
	DATA="$T/case/so ak"
	S=$T/case/state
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
	printf 'version=\nnvenc=%s\narchive=\narchive_sha256=\napi=%s\n' "${2-0}" "${1-127.0.0.1:28081}" >"$DATA/plan.env"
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
		chmod 755 "$top/$p"
	done
	echo "library $1" >"$top/lib/libavcodec.so.62.$1"
	ln -sf "libavcodec.so.62.$1" "$top/lib/libavcodec.so.62"
	echo licence | tee "$top/LICENSE" "$top/LICENSE-dejavu" "$top/LICENSE-ffmpeg/GPL" "$top/LICENSE-go/go/LICENSE" \
		${2+"$top/$2"} >"$top/openstreamer.example.yaml"
	tar -C "$T/release" -czf "$DATA/release/$name.tar.gz" "$name"
	set_plan version "$1"
	set_plan archive "$name.tar.gz"
	set_plan archive_sha256 "$(sha256sum <"$DATA/release/$name.tar.gz" | cut -c1-64)"
}

set_plan() {
	sed "s|^$1=.*|$1=$2|" "$DATA/plan.env" >"$T/plan.new"
	cat "$T/plan.new" >"$DATA/plan.env"
}

run_script() {
	script=$1
	shift
	if env PATH="$T/bin:$PATH" OSSOAK_ROOT="$ROOT" DATA="$DATA" S="$S" TMPDIR="$T/case/tmp" \
		sh "$HERE/$script.sh" "$@" >"$T/out" 2>"$T/err" </dev/null; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/out")
	ERR=$(cat "$T/err")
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
	case $CODE:$OUT$ERR in
	2:usage*) ;;
	*/* | *"$CANARY"* | *"$SECRET"* | *"$(sed -n 's/^archive_sha256=//p' "$DATA/plan.env")"*)
		bad "$what: the output holds a path or a value$nl$OUT$nl$ERR"
		return
		;;
	esac
	if [ -n "$(ls "$T/case/tmp")" ]; then
		bad "$what: the script left its temporary directory"
		return
	fi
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
		find . -path ./tmp -prune -o -printf '%P %y %m %l\n' | sort
		find . -path ./tmp -prune -o -type f -exec sha256sum {} + | sort -k 2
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

deviate() {
	(
		. "$HERE/lib.sh"
		printf '%s\n' "$SOAK_DEVIATIONS"
	) >"$T/deviations"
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
	rm -rf "${T:?}/pages"
	mkdir "$T/pages"
	cp -R "$DOCS/getting-started" "$DOCS/how-to" "$T/pages/"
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
}

trace() {
	grep -v '^rm .*<work>$' "$S/trace" | sed '/ tar /{
		s/v9\.9\.[0-9]*/<version>/g
		s/amd64/<arch>/g
	}'
}
