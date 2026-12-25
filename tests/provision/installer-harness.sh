#!/usr/bin/env bash
# Test seam for the provisioning acceptance test. It runs the production
# installer unchanged, except that release assets come from a local directory
# because the version under test is not published. Everything else (platform
# checks, packages, integrity, SSH, provisioning) is the real installer.
set -euo pipefail

[[ "$EUID" == 0 && $# -ge 2 ]] || exit 1
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
assets=$1
shift
source "$root/installer.sh"
download_release_asset() {
    local version=$1 name=$2 destination=$3
    [[ "$version" == v0.0.0-ci || "$version" == v0.0.1-ci ]] || die "Unexpected fixture release"
    cp -- "$assets/$name" "$destination"
}
main "$@"
