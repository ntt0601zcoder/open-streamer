#!/bin/sh
# Tests that the five files the server and the console share are the ones
# shared.sha256 records (R-RL12). A shared file is changed in the console
# first, with shared.sha256 in the same commit; the server then takes both.
# A change made in one repository alone turns this test red there.
#
# usage: sh scripts/release/shared.test.sh
set -eu

. "$(dirname -- "$0")/testlib.sh"

if (cd "$SCRIPTS" && sha256sum -c shared.sha256) >/dev/null 2>&1; then
	ok sums
else
	bad sums "a shared file differs from shared.sha256"
fi

names=$(sed 's/^[0-9a-f]\{64\}  //' "$SCRIPTS/shared.sha256" 2>/dev/null) || names=''
if [ "$names" = "fake-gh.sh
lib.sh
plan.sh
publish.sh
testlib.sh" ]; then
	ok names
else
	bad names "[$names]"
fi

finish
