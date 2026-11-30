#!/bin/sh
# Builds the static binary that runs as process 1. The compiler has no
# static link mode, so this emits C and links it with the runtime sources
# of the SDK, the native sources of the locked packages and the ones here.
set -eu
output=${1:-sinit}
compiler=$(command -v "${FOUNDATIONC:-foundationc}")
sdk=${FOUNDATION_SDK_ROOT:-$(dirname "$(dirname "$(readlink -f "$compiler")")")}
cache=${FOUNDATION_PACKAGE_CACHE:-$HOME/.cache/foundation/packages}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

"$compiler" emit-c . -o "$work/program.c"
runtime=$(ls "$sdk"/runtime/src/*.c | grep -vE 'core_print|_windows|wamr')
natives=""
for digest in $(sed -n 's/^package [^ ]* [^ ]* sha256:\([0-9a-f]*\) registry .*/\1/p' foundation.lock); do
    for source in "$cache/sha256/$digest"/native/*.c; do
        [ -f "$source" ] && natives="$natives $source"
    done
done
for source in native/*.c; do
    natives="$natives $source"
done
${CC:-cc} -O2 -flto -static -D_GNU_SOURCE -I"$sdk/runtime/include" -I"$sdk/runtime/src" \
    "$work/program.c" $runtime $natives -o "$output" -lz -lpthread -lm -ldl
${STRIP:-strip} "$output"
