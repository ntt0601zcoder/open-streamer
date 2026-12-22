# shellcheck shell=sh
# Reads the answers of ostranscoder's probes (docs/reference/cli.md).
# Sourced by scripts/bundle-ostranscoder.sh and scripts/test-nvenc.sh; it
# runs nothing itself, and no message holds a path.
#
#   encoders_list ARCH
#       the name of the list of the FFmpeg archive for amd64 or arm64, in
#       third_party/ffmpeg-notices/
#   required_encoders ARCH LIST_FILE
#       the names of the list's "encoders:" line, on one line: the software
#       encoders that the archive has and a bundle must have. It fails, with
#       the reason on stderr, when the line is missing or names nothing
#   missing_encoders NAMES ANSWER
#       those of NAMES that ANSWER, what -probe encoders printed, lacks, on
#       one line; nothing when it has them all. It fails when ANSWER is not
#       that probe's
#   nvenc_verdict CODEC STATUS ANSWER
#       what -probe nvenc CODEC, which printed ANSWER and exited STATUS,
#       says of the GPU: "CODEC: ok, max b-frames N", or that it has no
#       encoder of the codec. It fails, printing nothing, on any other
#       answer
#
# The functions are subshells, so that they leave no variable behind.

encoders_list() {
	case $1 in
	amd64) echo linux64.list ;;
	arm64) echo linuxarm64.list ;;
	*) return 1 ;;
	esac
}

required_encoders() (
	if ! list=$(encoders_list "$1"); then
		echo "bundle-ostranscoder: no FFmpeg archive list for the arch '$1'" >&2
		exit 1
	fi
	if [ ! -f "$2" ] || [ ! -r "$2" ]; then
		echo "bundle-ostranscoder: $list is missing" >&2
		exit 1
	fi
	if ! grep -q '^encoders:' "$2"; then
		echo "bundle-ostranscoder: $list has no encoders: line" >&2
		exit 1
	fi
	set -f
	# shellcheck disable=SC2046 # one word per name
	set -- $(sed -n 's/^encoders://p' "$2")
	if [ $# -eq 0 ]; then
		echo "bundle-ostranscoder: $list's encoders: line is empty" >&2
		exit 1
	fi
	echo "$*"
)

missing_encoders() (
	case $2 in
	encoders:*) has=" ${2#encoders:} " ;;
	*) exit 1 ;;
	esac
	lacks=''
	set -f
	for name in $1; do
		case $has in
		*" $name "*) ;;
		*) lacks="$lacks $name" ;;
		esac
	done
	[ -z "$lacks" ] || echo "${lacks# }"
)

nvenc_verdict() (
	said=${3#"nvenc $1: "}
	[ "$said" != "$3" ] || exit 1
	n=${said#ok, max b-frames }
	case $2:$n in
	4:"$said") # not "ok, …": exit 4 with an ok answer is no verdict
		[ -n "$said" ] || exit 1
		echo "$1: not supported by this GPU (exit 4; tests skipped)"
		;;
	0:"$said" | 0: | 0:*[!0-9]*) exit 1 ;;
	0:*) echo "$1: $said" ;;
	*) exit 1 ;;
	esac
)
