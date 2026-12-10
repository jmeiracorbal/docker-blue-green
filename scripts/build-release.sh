#!/usr/bin/env bash
# Build the release assets from a clean Git checkout. No host installation.
set -euo pipefail
export LC_ALL=C

if [[ $# -ne 2 ]]; then
    echo "Usage: bash scripts/build-release.sh VERSION ABSOLUTE_OUTPUT_DIRECTORY" >&2
    exit 1
fi

version=$1
output=$2
if [[ ! "$version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$ ]]; then
    echo "Invalid release version: $version (expected vMAJOR.MINOR.PATCH[-PRERELEASE])" >&2
    exit 1
fi
if [[ "$output" != /* || -e "$output" || -L "$output" ]]; then
    echo "Output must be an absolute path that does not exist" >&2
    exit 1
fi

cd "$(dirname "${BASH_SOURCE[0]}")/.."
if [[ -n "$(git status --porcelain)" ]]; then
    echo "Release builds require a clean Git checkout" >&2
    exit 1
fi

revision=$(git rev-parse --verify HEAD)
if [[ ! "$revision" =~ ^[0-9a-f]{40}$ ]]; then
    echo "Invalid source revision" >&2
    exit 1
fi

root=$(pwd -P)
parent=$(cd "$(dirname "$output")" && pwd -P)
if [[ "$parent" == "$root" || "$parent" == "$root/"* ]]; then
    echo "Release assets must be built outside the source checkout" >&2
    exit 1
fi

stage=$(mktemp -d "$parent/.bluegreen-release.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT

package=github.com/jmeiracorbal/docker-blue-green/internal/buildinfo
for platform in linux darwin; do
  for arch in amd64 arm64; do
    binary="$stage/bluegreen-$platform-$arch"
    CGO_ENABLED=0 GOOS="$platform" GOARCH="$arch" go build \
        -trimpath -buildvcs=true \
        -ldflags "-X $package.version=$version -X $package.revision=$revision" \
        -o "$binary" ./cmd/bluegreen

    metadata=$(go version -m "$binary")
    grep -Fqx $'\tbuild\tGOOS='"$platform" <<< "$metadata"
    grep -Fqx $'\tbuild\tGOARCH='"$arch" <<< "$metadata"
    grep -Fqx $'\tbuild\tCGO_ENABLED=0' <<< "$metadata"
    grep -Fqx $'\tbuild\tvcs.revision='"$revision" <<< "$metadata"
    grep -Fqx $'\tbuild\tvcs.modified=false' <<< "$metadata"

    if [[ "$platform" == linux ]]; then
        header=$(readelf -h "$binary")
        case "$arch" in
            amd64) grep -Eq 'Machine:[[:space:]]+Advanced Micro Devices X86-64$' <<< "$header" ;;
            arm64) grep -Eq 'Machine:[[:space:]]+AArch64$' <<< "$header" ;;
        esac
    else
        header=$(file -b "$binary")
        grep -Fq 'Mach-O 64-bit' <<< "$header"
        grep -Fq 'executable' <<< "$header"
        case "$arch" in
            amd64) grep -Fq 'x86_64' <<< "$header" ;;
            arm64) grep -Fq 'arm64' <<< "$header" ;;
        esac
    fi
  done
done

(
    cd "$stage"
    sha256sum bluegreen-linux-amd64 bluegreen-linux-arm64 bluegreen-darwin-amd64 bluegreen-darwin-arm64 > SHA256SUMS
    sha256sum --check --strict SHA256SUMS
)

mv -T -- "$stage" "$output"
