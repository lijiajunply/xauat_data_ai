#!/bin/sh
set -eu

project_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
image=${IMAGE:-xauat-data-ai:local}
platform=${PLATFORM:-}
archive=${ARCHIVE:-}

set -- --tag "$image"
if [ -n "$platform" ]; then
    set -- "$@" --platform "$platform"
fi

docker build "$@" "$project_dir"

if [ -n "$archive" ]; then
    mkdir -p -- "$(dirname -- "$archive")"
    tmp_archive=$(mktemp "${archive}.XXXXXX")
    trap 'rm -f -- "$tmp_archive"' EXIT
    trap 'exit 1' HUP INT TERM
    docker image save --output "$tmp_archive" "$image"
    mv -- "$tmp_archive" "$archive"
    printf 'Saved %s to %s\n' "$image" "$archive"
fi
