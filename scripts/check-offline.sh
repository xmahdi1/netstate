#!/bin/sh
set -eu

trace=$(mktemp)
trap 'rm -- "$trace"' EXIT

status=0
strace -f -qq -e trace=%network -e signal=none -o "$trace" -- "$@" || status=$?
if [ -s "$trace" ]; then
    printf 'Offline tests made a network system call.\n' >&2
    exit 1
fi
exit "$status"
