#!/bin/sh
# Tests scripts/release/promoted.sh (R-RL9, R-RL12) against fake-gh.sh. No
# row reaches GitHub, and promoted.sh makes no write: the fake records every
# write it is asked for, and each row checks there was none. The real gh is
# never run: the fake is first on PATH, a trap "gh" that records any call
# comes second (row real-gh-never-run), and GH_CONFIG_DIR is an empty
# directory. GH_TOKEN is a dummy value that no row may print (row
# no-token-printed). sleep is a stand-in that records its argument, so the
# retry of Latest is counted without waiting.
#
# usage: sh scripts/release/promoted.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

# testlib.sh clears the variables of plan.sh and publish.sh; these are
# promoted.sh's own.
env_clear RELEASE_RETRY_SLEEP RELEASE_WORK

F1='release: the version is not vMAJOR.MINOR.PATCH'
UNREAD='release: GitHub could not be read'
NOT_PROMOTED='release: v2.0.1 is not promoted: it is still a pre-release or a draft'
TICK='edit the release, tick "Set as the latest release", then run this again'
IS_LATEST='release: v2.0.1 is promoted and is the latest release'

# The fake first on PATH (through a wrapper that logs every call), the trap
# second; sleep's stand-in in its own directory; no credentials anywhere.
mkdir -p "$T/fakebin" "$T/trapbin" "$T/sleepbin" "$T/gh-config" "$T/tmp"
RUN_TMP=$T/tmp
RUN_BIN=$T/fakebin
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\necho "$*" >>"%s/gh-called"\nexec sh "%s/fake-gh.sh" "$@"\n' "$T" "$SCRIPTS" >"$T/fakebin/gh"
printf '#!/bin/sh\necho "$*" >>"%s/real-gh-ran"\nexit 99\n' "$T" >"$T/trapbin/gh"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\nprintf "%%s " "$*" >>"%s/sleeps"\n' "$T" >"$T/sleepbin/sleep"
chmod 0755 "$T/fakebin/gh" "$T/trapbin/gh" "$T/sleepbin/sleep"
env_set GH_CONFIG_DIR "$T/gh-config"
env_set GH_TOKEN SENTINEL-TOKEN
env_set FAKE_GH "$T/fake"
TOKEN_SEEN=''

# stage: the state of row ok. TAG=v2.0.1, GH_REPO=o/r,
# RELEASE_RETRY_SLEEP=0; v2.0.1 promoted with 5 assets; v2.0.0 and v2.0.1
# promoted; Latest names v2.0.1. No call, no sleep recorded yet.
stage() {
	cd "$T" || exit 1
	rm -rf "${T:?}/fake"
	rm -f "$T/gh-called" "$T/sleeps"
	mkdir -p "$T/fake"
	env_set TAG v2.0.1
	env_set GH_REPO o/r
	env_set RELEASE_RETRY_SLEEP 0
	echo 'false false 5' >"$T/fake/after"
	printf '1 false false v2.0.0\n2 false false v2.0.1\n' >"$T/fake/releases"
	echo v2.0.1 >"$T/fake/latest"
}

# fake NAME TEXT: the fake's state file NAME holds TEXT and a newline.
fake() {
	printf '%s\n' "$2" >"$T/fake/$1"
}

# prom: runs promoted.sh; sets CODE, OUT, ERR, and READS (how often Latest
# was read), SLEEPS (the arguments of sleep), CALLED (every gh call),
# WRITES (the fake's write log).
prom() {
	if env TMPDIR="$RUN_TMP" PATH="$RUN_BIN:$T/trapbin:$T/sleepbin:$PATH" sh "$SCRIPTS/promoted.sh" >"$T/prom.out" 2>"$T/prom.err"; then
		CODE=0
	else
		CODE=$?
	fi
	OUT=$(cat "$T/prom.out")
	ERR=$(cat "$T/prom.err")
	READS=0
	if [ -f "$T/fake/latest-reads" ]; then
		READS=$(cat "$T/fake/latest-reads")
	fi
	SLEEPS=''
	if [ -f "$T/sleeps" ]; then
		SLEEPS=$(cat "$T/sleeps")
	fi
	CALLED=''
	if [ -f "$T/gh-called" ]; then
		CALLED=$(cat "$T/gh-called")
	fi
	WRITES=''
	if [ -f "$T/fake/calls" ]; then
		WRITES=$(cat "$T/fake/calls")
	fi
	case "$OUT$ERR" in
	*SENTINEL-TOKEN*) TOKEN_SEEN="$TOKEN_SEEN $ROW" ;;
	esac
}

# wantr NAME CODE OUT ERR READS SLEEPS: want, then Latest's reads, the
# sleeps between them, and no write.
wantr() {
	want "$1" "$2" "$3" "$4"
	if [ "$READS" = "$5" ] && [ "$SLEEPS" = "$6" ] && [ -z "$WRITES" ]; then
		ok "$1 (reads)"
	else
		bad "$1 (reads)" "
  latest reads: $READS (want $5)
  sleeps: [$SLEEPS] (want [$6])
  writes: [$WRITES] (want none)"
	fi
}

# not_called NAME: ok when promoted.sh ran no gh at all.
not_called() {
	if [ -z "$CALLED" ]; then
		ok "$1 (gh not called)"
	else
		bad "$1 (gh not called)" "[$CALLED]"
	fi
}

# tmp_empty NAME: ok when nothing is left in TMPDIR, T/tmp.
tmp_empty() {
	left=$(ls -A "$T/tmp")
	if [ -z "$left" ]; then
		ok "$1"
	else
		bad "$1" "[$left]"
	fi
}

# The plan's rows (Task 10).
ROW=ok
stage
prom
wantr ok 0 'tag=v2.0.1' "$IS_LATEST" 1 ''
tmp_empty ok-tmp-empty

# Exactly these reads, in this order: the release, the list, Latest.
if [ "$CALLED" = "api repos/o/r/releases/tags/v2.0.1 --jq \"\(.draft) \(.prerelease) \(.assets | length)\"
api --paginate repos/o/r/releases?per_page=100 --jq .[] | \"\(.id) \(.draft) \(.prerelease) \(.tag_name)\"
api repos/o/r/releases/latest --jq .tag_name" ]; then
	ok ok-calls
else
	bad ok-calls "[$CALLED]"
fi

ROW=prerelease
stage
fake after 'false true 5'
prom
wantr prerelease 1 '' "$NOT_PROMOTED" 0 ''

ROW=draft
stage
fake after 'true false 5'
prom
wantr draft 1 '' "$NOT_PROMOTED" 0 ''

ROW=draft-prerelease
stage
fake after 'true true 5'
prom
wantr draft-prerelease 1 '' "$NOT_PROMOTED" 0 ''

ROW=none
stage
rm -f "$T/fake/after"
prom
wantr none 1 '' 'release: v2.0.1 has no release' 0 ''

ROW=latest-not-moved
stage
fake latest v2.0.0
prom
wantr latest-not-moved 1 '' "release: v2.0.1 is promoted but Latest is v2.0.0: $TICK" 6 '0 0 0 0 0 '
tmp_empty latest-not-moved-tmp-empty

ROW=latest-lags
stage
printf '404\nv2.0.0\nv2.0.1\n' >"$T/fake/latest"
prom
wantr latest-lags 0 'tag=v2.0.1' "$IS_LATEST" 3 '0 0 '

ROW=older-promoted-late
stage
env_set TAG v2.0.0
fake after 'false false 5'
fake latest v2.0.1
prom
wantr older-promoted-late 0 'tag=v2.0.0' 'release: v2.0.0 is promoted; v2.0.1 is higher, so Latest is not checked' 0 ''

ROW=bad-tag
stage
env_set TAG v2.0.1-rc.1
prom
wantr bad-tag 1 '' "$F1" 0 ''
not_called bad-tag

ROW=read-fails
stage
fake break 500
prom
wantr read-fails 1 '' "$UNREAD" 0 ''

# Beyond the plan's rows.

# The retry's sleep is 5 seconds unless RELEASE_RETRY_SLEEP says otherwise.
ROW=sleep-default
stage
env_clear RELEASE_RETRY_SLEEP
printf '404\nv2.0.1\n' >"$T/fake/latest"
prom
wantr sleep-default 0 'tag=v2.0.1' "$IS_LATEST" 2 '5 '

ROW=sleep-set
stage
env_set RELEASE_RETRY_SLEEP 2
fake latest v2.0.0
prom
wantr sleep-set 1 '' "release: v2.0.1 is promoted but Latest is v2.0.0: $TICK" 6 '2 2 2 2 2 '

# An empty or garbled value is refused, never defaulted.
for v in '' x 1.5 -1 ' 1' '1 '; do
	ROW="sleep-bad[$v]"
	stage
	env_set RELEASE_RETRY_SLEEP "$v"
	prom
	wantr "sleep-bad[$v]" 1 '' 'release: RELEASE_RETRY_SLEEP is not a number of seconds' 0 ''
	not_called "sleep-bad[$v]"
done

# Latest never answers within the six reads.
ROW=latest-none
stage
fake latest 404
prom
wantr latest-none 1 '' "release: v2.0.1 is promoted but Latest is none: $TICK" 6 '0 0 0 0 0 '

ROW=latest-missing
stage
rm -f "$T/fake/latest"
prom
wantr latest-missing 1 '' "release: v2.0.1 is promoted but Latest is none: $TICK" 6 '0 0 0 0 0 '

# Latest names it at the sixth read, the last one.
ROW=latest-sixth
stage
printf '404\n404\nv2.0.0\nv2.0.0\n404\nv2.0.1\n' >"$T/fake/latest"
prom
wantr latest-sixth 0 'tag=v2.0.1' "$IS_LATEST" 6 '0 0 0 0 0 '

# The message quotes the last read, a 404 included.
ROW=latest-last-404
stage
printf 'v2.0.0\n404\n' >"$T/fake/latest"
prom
wantr latest-last-404 1 '' "release: v2.0.1 is promoted but Latest is none: $TICK" 6 '0 0 0 0 0 '

# A tag GitHub holds that is not of the final form is never quoted.
ROW=latest-odd
stage
fake latest 'nightly/../x'
prom
wantr latest-odd 1 '' "release: v2.0.1 is promoted but Latest is another tag: $TICK" 6 '0 0 0 0 0 '

# Latest is compared whole: v2.0.10 begins with v2.0.1 and is not it.
ROW=latest-prefix
stage
fake releases '2 false false v2.0.1'
fake latest v2.0.10
prom
wantr latest-prefix 1 '' "release: v2.0.1 is promoted but Latest is v2.0.10: $TICK" 6 '0 0 0 0 0 '

# Only promoted releases of the final form count as higher: a pre-release,
# a draft, an rc or another name above TAG does not spare the check.
ROW=above-not-promoted
stage
printf '1 false false v2.0.0\n2 false false v2.0.1\n3 false true v2.1.0\n4 true false v2.2.0\n5 true true v2.3.0\n6 false false v3.0.0-rc.1\n7 false false vfoo\n8 false false v10\n' >"$T/fake/releases"
fake latest v2.0.0
prom
wantr above-not-promoted 1 '' "release: v2.0.1 is promoted but Latest is v2.0.0: $TICK" 6 '0 0 0 0 0 '

# Numbers, not strings: v2.0.10 is above v2.0.9.
ROW=numeric
stage
env_set TAG v2.0.10
printf '1 false false v2.0.9\n2 false false v2.0.10\n' >"$T/fake/releases"
fake latest v2.0.10
prom
wantr numeric 0 'tag=v2.0.10' 'release: v2.0.10 is promoted and is the latest release' 1 ''

ROW=numeric-older
stage
env_set TAG v2.0.9
printf '1 false false v2.0.9\n2 false false v2.0.10\n' >"$T/fake/releases"
fake latest v2.0.10
prom
wantr numeric-older 0 'tag=v2.0.9' 'release: v2.0.9 is promoted; v2.0.10 is higher, so Latest is not checked' 0 ''

# The list has not caught up with the promotion: TAG is judged against the
# others all the same.
ROW=list-lags
stage
fake releases '1 false false v2.0.0'
prom
wantr list-lags 0 'tag=v2.0.1' "$IS_LATEST" 1 ''

# The first promoted release.
ROW=first
stage
fake releases '2 false false v2.0.1'
prom
wantr first 0 'tag=v2.0.1' "$IS_LATEST" 1 ''

ROW=list-empty
stage
: >"$T/fake/releases"
prom
wantr list-empty 0 'tag=v2.0.1' "$IS_LATEST" 1 ''

# A 404 for the list is a failure to read, never an empty list.
ROW=list-404
stage
fake releases 404
prom
wantr list-404 1 '' "$UNREAD" 0 ''

# What GitHub answered for the release is not two flags and a count.
for a in 'maybe false 5' 'false' '' 'false false' 'false false 5 x'; do
	ROW="after-garbled[$a]"
	stage
	fake after "$a"
	prom
	wantr "after-garbled[$a]" 1 '' "$UNREAD" 0 ''
done

# A failure to read Latest is not "not yet": it stops at once.
ROW=latest-read-fails
stage
mkdir -p "$T/latestbin"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\nif [ "$2" = repos/o/r/releases/latest ]; then\n\techo "gh: boom $GH_TOKEN (HTTP 502)" >&2\n\texit 1\nfi\nexec sh "%s/fake-gh.sh" "$@"\n' "$SCRIPTS" >"$T/latestbin/gh"
chmod 0755 "$T/latestbin/gh"
RUN_BIN=$T/latestbin
prom
RUN_BIN=$T/fakebin
wantr latest-read-fails 1 '' "$UNREAD" 0 ''
tmp_empty latest-read-fails-tmp-empty

# The tag is checked before anything else, set or not.
for v in '' v2.0 V2.0.1 v02.0.1 'v2.0.1 ' 'v2.0.1
v2.0.2'; do
	ROW="tag-bad[$v]"
	stage
	env_set TAG "$v"
	prom
	wantr "tag-bad[$v]" 1 '' "$F1" 0 ''
	not_called "tag-bad[$v]"
done

ROW=tag-unset
stage
env_clear TAG
prom
wantr tag-unset 1 '' "$F1" 0 ''
not_called tag-unset

for v in '' o o/ /r o/r/x 'o /r' 'o/r;x'; do
	ROW="repo-bad[$v]"
	stage
	env_set GH_REPO "$v"
	prom
	wantr "repo-bad[$v]" 1 '' 'release: GH_REPO is not owner/name' 0 ''
	not_called "repo-bad[$v]"
done

ROW=repo-unset
stage
env_clear GH_REPO
prom
wantr repo-unset 1 '' 'release: GH_REPO is not owner/name' 0 ''
not_called repo-unset

# The work directory: a TMPDIR that is missing or not writable. mktemp's
# own message names the directory, so only the release: line is printed.
ROW=tmpdir-missing
stage
RUN_TMP=$T/nosuch
prom
RUN_TMP=$T/tmp
wantr tmpdir-missing 1 '' 'release: a work directory cannot be made' 0 ''
not_called tmpdir-missing
tmp_empty tmpdir-missing-tmp-empty

ROW=tmpdir-readonly
stage
mkdir -p "$T/ro"
chmod 0500 "$T/ro"
if [ -w "$T/ro" ]; then
	ok 'tmpdir-readonly (skipped: root writes to a 0500 directory)'
else
	RUN_TMP=$T/ro
	prom
	RUN_TMP=$T/tmp
	wantr tmpdir-readonly 1 '' 'release: a work directory cannot be made' 0 ''
	not_called tmpdir-readonly
fi
chmod 0700 "$T/ro"
tmp_empty tmpdir-readonly-tmp-empty

# gh's stderr goes into the work directory, which is removed after a
# refusal from a read.
ROW=read-fails-tmp
stage
fake break 503
prom
want read-fails-tmp 1 '' "$UNREAD"
tmp_empty read-fails-tmp-empty

# A run cancelled while gh runs (the runner signals every process of the
# step): the gh stand-in writes to stderr, then sends TERM to its parent, the
# shell that runs gh_try, and to promoted.sh itself. Nothing is left in
# TMPDIR.
ROW=cancelled
stage
mkdir -p "$T/hangbin"
rm -f "$T/hang.pid"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\necho "gh: some error text" >&2\ni=0\nwhile [ ! -s "%s/hang.pid" ] && [ "$i" -lt 20 ]; do\n\tsleep 1\n\ti=$((i + 1))\ndone\nkill -TERM "$(cat "%s/hang.pid")" "$PPID"\nexit 1\n' "$T" "$T" >"$T/hangbin/gh"
chmod 0755 "$T/hangbin/gh"
env TMPDIR="$T/tmp" PATH="$T/hangbin:$T/trapbin:$PATH" sh "$SCRIPTS/promoted.sh" >"$T/prom.out" 2>"$T/prom.err" &
echo "$!" >"$T/hang.pid"
if wait "$!"; then
	CODE=0
else
	CODE=$?
fi
OUT=$(cat "$T/prom.out")
ERR=''
want cancelled 1 '' -
tmp_empty cancelled-tmp-empty

# The same during the retry of Latest: the stand-in answers every read
# through the fake and stops at the second read of Latest.
ROW=cancelled-retry
stage
fake latest 404
rm -f "$T/hang.pid" "$T/hang.n"
# shellcheck disable=SC2016 # the $ is for the stand-in, not for printf
printf '#!/bin/sh\nif [ "$2" != repos/o/r/releases/latest ]; then\n\texec sh "%s/fake-gh.sh" "$@"\nfi\nif [ ! -e "%s/hang.n" ]; then\n\t: >"%s/hang.n"\n\texec sh "%s/fake-gh.sh" "$@"\nfi\necho "gh: some error text" >&2\ni=0\nwhile [ ! -s "%s/hang.pid" ] && [ "$i" -lt 20 ]; do\n\tsleep 1\n\ti=$((i + 1))\ndone\nkill -TERM "$(cat "%s/hang.pid")" "$PPID"\nexit 1\n' "$SCRIPTS" "$T" "$T" "$SCRIPTS" "$T" "$T" >"$T/hangbin/gh"
env TMPDIR="$T/tmp" PATH="$T/hangbin:$T/trapbin:$PATH" sh "$SCRIPTS/promoted.sh" >"$T/prom.out" 2>"$T/prom.err" &
echo "$!" >"$T/hang.pid"
if wait "$!"; then
	CODE=0
else
	CODE=$?
fi
OUT=$(cat "$T/prom.out")
ERR=''
want cancelled-retry 1 '' -
if [ -e "$T/hang.n" ]; then
	ok cancelled-retry-second-read
else
	bad cancelled-retry-second-read 'Latest was never read'
fi
tmp_empty cancelled-retry-tmp-empty

tmp_empty tmp-empty-at-end

if [ -z "$TOKEN_SEEN" ]; then
	ok no-token-printed
else
	bad no-token-printed "in:$TOKEN_SEEN"
fi

if [ ! -e "$T/real-gh-ran" ]; then
	ok real-gh-never-run
else
	bad real-gh-never-run "$(cat "$T/real-gh-ran")"
fi

finish
