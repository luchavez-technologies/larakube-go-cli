# Says how a command is doing, then what it printed. $1 is the run's ID, $2 how many bytes were read
# before, or "end" for only the newest, and $3 how many to print at most.
dir="${TMPDIR:-/tmp}/larakube-run-$1"
[ -d "$dir" ] || exit 66

# How it ended comes first: once that is known, nothing more is printed.
state=running code=0
if [ -f "$dir/exit" ]; then
    state=ended code=$(cat "$dir/exit")
    [ -f "$dir/late" ] && state=late
    [ -f "$dir/stop" ] && state=stopped
elif [ -n "$(find "$dir/alive" -mmin +1 2>/dev/null)" ]; then
    state=lost
fi
size=$(($(wc -c <"$dir/out")))

from=$2
[ "$from" = end ] && from=$((size - $3))
# Less than before means it printed so much that it started over.
if [ "$from" -lt 0 ] || [ "$from" -gt "$size" ]; then from=0; fi

echo "$state $code $from"
tail -c "+$((from + 1))" "$dir/out" | head -c "$3"
