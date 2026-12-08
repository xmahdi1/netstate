#!/bin/sh
set -eu
export NETSTATE_TEST_OFFLINE=1

trace=$(mktemp)
trap 'rm -- "$trace"' EXIT

for attempt in 1 2 3; do
    strace -f -qq -e trace=%network -e signal=none -o "$trace" -- "$@" || exit "$?"
    if [ ! -s "$trace" ]; then
        exit 0
    fi
    # strace can end a thread trace with an unnamed detach record. Require
    # a clean run before passing, and fail immediately on a named call.
    if grep -qvE '^[[:digit:]]+[[:blank:]]+\?\?\?\( <detached \.\.\.>$' "$trace"; then
        printf 'Offline tests made a network system call.\n' >&2
        exit 1
    fi
    if [ "$attempt" -lt 3 ]; then
        printf 'Offline trace ended with an unnamed detach record. Repeating the test.\n' >&2
    fi
done
printf 'Offline trace remained incomplete after three attempts.\n' >&2
exit 1
