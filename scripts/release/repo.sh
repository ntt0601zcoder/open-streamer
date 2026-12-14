# scripts/release/repo.sh: the server's part of the release scripts.
# Sourced after lib.sh, with the repository's root as the current directory.
#
#   release_version     prints VERSION's content as it is (cat VERSION);
#                       plan.sh strips the one newline and judges the rest
#   release_checks V    the server's refusals: F9, console.lock does not pin
#                       a release (its version line is not vMAJOR.MINOR.PATCH,
#                       or there is no lock); F10, the lock's MAJOR.MINOR is
#                       not V's (PATCH numbers are independent, R-RL10);
#                       F12, docs/releases/V.md is not a file: V's release
#                       notes page, which the bump pull request renames
#                       from docs/releases/unreleased.md (M6c's R-DC6)
#   release_assets V    prints "SHA256SUMS" and, for each line of
#                       scripts/release/platforms.txt, open-streamer-V-<name>
#                       and .tar.gz, or .zip when GOOS is windows; sorted with
#                       LC_ALL=C. A file that is missing, empty, or holds a
#                       line other than "name GOOS GOARCH [VAR=value]" (the
#                       form internal/release's TestPlatformsFile checks) is
#                       refused, so no release is cut from a short list

release_version() {
	cat VERSION
}

# The lock's version is read as ci.yml reads it: the first "version" line.
release_checks() {
	_rc=$(awk '$1 == "version" { print $2; exit }' internal/console/console.lock 2>/dev/null) || _rc=''
	is_final "$_rc" || fail 'console.lock does not pin a release'
	[ "$(minor_of "$_rc")" = "$(minor_of "$1")" ] ||
		fail "console.lock pins $_rc, which does not share MAJOR.MINOR with $1"
	[ -f "docs/releases/$1.md" ] ||
		fail "docs/releases/$1.md is missing: rename docs/releases/unreleased.md in the bump pull request"
}

release_assets() {
	_ra=$(LC_ALL=C awk -v v="$1" '
		NF < 3 || NF > 4 || $1 !~ /^[a-z0-9]+-[a-z0-9]+$/ || $2 !~ /^[a-z0-9]+$/ ||
			$3 !~ /^[a-z0-9]+$/ || (NF == 4 && $4 !~ /^GO[A-Z0-9]+=[a-z0-9]+$/) {
			bad = 1
			exit
		}
		{ print "open-streamer-" v "-" $1 ($2 == "windows" ? ".zip" : ".tar.gz") }
		END { if (bad || NR == 0) exit 1 }
	' scripts/release/platforms.txt 2>/dev/null) ||
		fail 'scripts/release/platforms.txt is not a list of platforms'
	printf 'SHA256SUMS\n%s\n' "$_ra" | LC_ALL=C sort
}
