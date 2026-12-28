#!/bin/sh
# Downloads the source of what the driver embeds, as the file sources pins it,
# into a directory, and checks every file. A release runs it, so that none is
# published with a link that is dead, and whoever pushes a release's tag runs
# it to keep the copy that the release offers for three years
# (docs/releasing.md).
#
# Output, for the kernel and each of Alpine's recipes:
#   <dir>/<name>-<version>/recipe/  the kernel's script and required config from
#                                   here, or the whole recipe directory of
#                                   Alpine's aports at the pinned commit
#   <dir>/<name>-<version>/<file>   each upstream file
#   <dir>/licenses/<name>-<path>    the licence texts in them
# A file already there is checked and not downloaded again.
#
# Dependencies: curl, git, tar with xz and bzip2, sha256sum and sha512sum, or
#               shasum
# Usage: tools/firecracker-vm/fetch-sources.sh <dir>

set -eu

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
APORTS="https://github.com/alpinelinux/aports"

if [ $# -ne 1 ] || [ -z "$1" ]; then
    echo "Usage: $0 <dir>" >&2
    exit 2
fi
mkdir -p "$1/licenses"
DIR="$(cd "$1" && pwd)"
CLONE="$(mktemp -d)"
trap 'rm -rf "$CLONE"' EXIT

fail() {
    echo "Error: $*" >&2
    exit 1
}

# copy_build VERSION: what this repository compiles the kernel with, which must
# be the version pinned.
copy_build() {
    grep -qxF "KERNEL_VERSION=\"$1\"" "$SCRIPT_DIR/build-kernel.sh" ||
        fail "build-kernel.sh builds another version of the kernel than $1"
    mkdir -p "$OUT/recipe"
    cp "$SCRIPT_DIR/build-kernel.sh" "$SCRIPT_DIR/kernel-required.config" "$OUT/recipe/"
}

# fetch_recipe NAME VERSION COMMIT: git checks what it fetches against the
# commit. The recipe must be the version pinned.
fetch_recipe() {
    echo "Alpine's recipe $1 $2..."
    git init -q "$CLONE/$1"
    git -C "$CLONE/$1" remote add origin "$APORTS"
    git -C "$CLONE/$1" fetch -q --depth 1 --filter=blob:none origin "$3" ||
        fail "$APORTS does not give the commit $3"
    git -C "$CLONE/$1" checkout -q FETCH_HEAD -- "main/$1" ||
        fail "the commit $3 of $APORTS has no main/$1"
    rm -rf "$OUT/recipe"
    cp -R "$CLONE/$1/main/$1" "$OUT/recipe"
    if ! grep -qx "pkgver=${2%-r*}" "$OUT/recipe/APKBUILD" ||
        ! grep -qx "pkgrel=${2##*-r}" "$OUT/recipe/APKBUILD"; then
        fail "the commit $3 of $APORTS builds another version of $1 than $2"
    fi
}

# fetch_file SUM URL: build-kernel.sh or the APKBUILD must give the file that
# sum, a SHA-256 or a SHA-512 by its length.
fetch_file() {
    FILE="$OUT/${2##*/}"
    grep -qF "$1" "$OUT/recipe/$SUMS" ||
        fail "$OUT/recipe/$SUMS does not give the sum pinned for $2"
    if [ ! -f "$FILE" ]; then
        echo "Downloading $2..."
        curl -fL --no-progress-meter --retry 3 -o "$FILE.part" "$2" ||
            fail "$2 cannot be downloaded: a release must link and offer this source"
        mv "$FILE.part" "$FILE"
    fi
    bits=512
    [ "${#1}" -eq 128 ] || bits=256
    # macOS ships shasum but not sha256sum or sha512sum.
    if command -v "sha${bits}sum" >/dev/null 2>&1; then
        sum="$("sha${bits}sum" <"$FILE")"
    else
        sum="$(shasum -a "$bits" <"$FILE")"
    fi
    [ "${sum%% *}" = "$1" ] ||
        fail "$FILE is not the file tools/firecracker-vm/sources pins: its SHA-$bits is ${sum%% *}"
}

# The commands in the loop read nothing: its input is the file sources.
while read -r kind a b c _; do
    case "$kind" in
    '' | '#'*) ;;
    build)
        NAME="$a" OUT="$DIR/$a-$b" SUMS=build-kernel.sh
        copy_build "$b"
        ;;
    recipe)
        NAME="$a" OUT="$DIR/$a-$b" SUMS=APKBUILD
        mkdir -p "$OUT"
        fetch_recipe "$a" "$b" "$c" </dev/null
        ;;
    file) fetch_file "$a" "$b" </dev/null ;;
    license)
        # The path without the archive's own top directory
        text="$(echo "${a#*/}" | tr / -)"
        tar -xOf "$FILE" "$a" >"$DIR/licenses/$NAME-$text" </dev/null ||
            fail "$FILE has no $a"
        ;;
    *) fail "tools/firecracker-vm/sources has a line that starts with $kind" ;;
    esac
done <"$SCRIPT_DIR/sources"

echo "Every pinned source file is in $DIR"
