#!/bin/sh
# audit.sh partial|final OUTDIR [HEAD_DIR]: extracts internal/e2e of the
# commit in tools/e2etool/BASE into OUTDIR/base and audits HEAD_DIR
# (default: the repository's internal/e2e) against it with the M6t map.
# partial lets a unit still sit in its old file; naming_test.go is new.
set -eu

usage() {
	echo "usage: sh tools/e2etool/audit.sh partial|final OUTDIR [HEAD_DIR]" >&2
	exit 2
}

[ $# -ge 2 ] && [ $# -le 3 ] || usage
case "$1" in
partial) partial=-partial ;;
final) partial= ;;
*) usage ;;
esac

root=$(git rev-parse --show-toplevel)
mkdir -p "$2"
out=$(cd "$2" && pwd)
if [ $# -eq 3 ]; then
	head=$(cd "$3" && pwd)
else
	head=$root/internal/e2e
fi
base=$(cat "$root/tools/e2etool/BASE")

rm -rf "$out/base"
mkdir -p "$out/base"
git -C "$root" archive "$base" internal/e2e | tar -x -C "$out/base"

cd "$root/tools/e2etool"
exec go run . audit -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv \
	-base "$out/base/internal/e2e" -head "$head" $partial -allow-new naming_test.go -out "$out"
