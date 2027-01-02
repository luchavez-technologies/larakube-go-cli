# Starts a command in the container it runs in, and returns at once. $1 is the run's ID, $2 how many
# seconds it may take, $3 the command. Asked again with the same ID, it starts nothing.
home="${TMPDIR:-/tmp}"
dir="$home/larakube-run-$1"
mode=$(umask)
umask 077

# What earlier runs printed is kept for a while, in case it is asked for again.
find "$home" -maxdepth 1 -name 'larakube-run-*' -mmin +120 -exec rm -rf {} + 2>/dev/null

if ! mkdir "$dir" 2>/dev/null; then
    [ -d "$dir" ] && exit 0
    exit 73
fi
: >"$dir/out"
: >"$dir/alive"

# A session of its own, so that stopping the command also stops what it started.
own=
command -v setsid >/dev/null 2>&1 && own=setsid

$own sh -c '
    dir=$1 limit=$2 command=$3 mode=$4 own=$5
    ( umask "$mode"; exec $own sh -c "$command" ) >>"$dir/out" 2>&1 </dev/null &
    pid=$!

    stop() {
        if [ -n "$own" ]; then kill -s "$1" -- "-$pid"; else kill -s "$1" "$pid"; fi 2>/dev/null
    }

    (
        waited=0
        while [ "$waited" -lt "$limit" ] && [ ! -e "$dir/stop" ]; do
            sleep 1
            [ -e "$dir/exit" ] && exit
            waited=$((waited + 1))
            : >"$dir/alive"
            # A command that prints without end must not fill the disk of the app.
            if [ "$(wc -c <"$dir/out")" -gt 5000000 ]; then : >"$dir/out"; fi
        done
        [ -e "$dir/stop" ] || : >"$dir/late"
        stop TERM
        sleep 5
        # What it started may still be there after the command itself ended.
        if [ -n "$own" ] || [ ! -e "$dir/exit" ]; then stop KILL; fi
    ) &

    wait "$pid"
    echo "$?" >"$dir/exit.new"
    mv "$dir/exit.new" "$dir/exit"
    # Most images have nothing that clears up after a process whose parent is gone.
    wait
' larakube "$dir" "$2" "$3" "$mode" "$own" >/dev/null 2>&1 </dev/null &
