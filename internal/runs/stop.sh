# Asks for a command to be stopped. What watches it does so within a second. $1 is the run's ID.
dir="${TMPDIR:-/tmp}/larakube-run-$1"
[ -d "$dir" ] || exit 66
[ -e "$dir/exit" ] || : >"$dir/stop"
