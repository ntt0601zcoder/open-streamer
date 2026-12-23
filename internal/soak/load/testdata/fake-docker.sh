#!/bin/sh
# A docker client for the tests of this package. It is run through a link in
# a directory of the test's own, where it finds its state and keeps its log:
#
#   log         the arguments of each call, one a line, then a line "--"
#   c/<name>    a container: its label and its state. Removing the file ends it
#   started     what inspect prints
#   out, err    what an attached container prints, once it has started
#   exit        the exit code of a container
#   hold        an attached container runs until its file is gone
#   waiting     written once a wait has found its container
#   fail-<cmd>  that command fails
dir=$(dirname "$0")
cmd=$1

call=
for a; do
	call="$call$a
"
done
printf '%s--\n' "$call" >>"$dir/log"

mkdir -p "$dir/c"
if [ -e "$dir/fail-$cmd" ]; then
	echo "the daemon's words" >&2
	exit 125
fi
code=0
[ -e "$dir/exit" ] && code=$(cat "$dir/exit")

until_gone() {
	while [ -e "$dir/c/$1" ]; do sleep 0.02; done
}

case $cmd in
ps)
	for f in "$dir"/c/*; do
		[ -e "$f" ] && echo "${f##*/} $(cat "$f")"
	done
	exit 0
	;;
inspect)
	cat "$dir/started" 2>/dev/null || exit 1
	;;
wait)
	for name; do :; done
	[ -e "$dir/c/$name" ] || exit 1
	: >"$dir/waiting"
	until_gone "$name"
	echo "$code"
	;;
stop)
	for name; do :; done
	[ -e "$dir/c/$name" ] || exit 1
	rm -f "$dir/c/$name"
	;;
rm)
	shift 2
	for name; do rm -f "$dir/c/$name"; done
	;;
run)
	name= label= detach=
	while [ $# -gt 0 ]; do
		case $1 in
		-d) detach=1 ;;
		--name) name=$2 ;;
		--label) label=${2#*=} ;;
		esac
		shift
	done
	if [ -e "$dir/c/$name" ]; then
		echo "the name is in use" >&2
		exit 125
	fi
	echo "$label running" >"$dir/c/$name"
	if [ -n "$detach" ]; then
		echo 0123456789abcdef
		exit 0
	fi
	[ -e "$dir/out" ] && cat "$dir/out"
	[ -e "$dir/err" ] && cat "$dir/err" >&2
	[ -e "$dir/hold" ] && until_gone "$name"
	rm -f "$dir/c/$name"
	exit "$code"
	;;
*)
	exit 2
	;;
esac
