#!/bin/sh
# An ffmpeg for the tests of the Host runner: see fakeFFmpeg in host_test.go.
for a; do
	case $a in
	*.mp4) echo made >"$a" ;;
	hold) trap 'exit 7' TERM ;;
	deaf) trap '' TERM ;;
	esac
done
echo one >&2
echo two >&2
# Last: a test that has read it may stop the program at once.
echo out
case $1 in
hold | deaf) while :; do sleep 0.02; done ;;
esac
