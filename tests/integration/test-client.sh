#!/usr/bin/env bash
# Test the actual release assets on the matching native runner.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$root"
source "$root/installer.sh"
[[ $# == 2 && "$EUID" -ne 0 ]] || die "Usage: test-client.sh ASSET_DIRECTORY VERSION (as a normal user)"
assets=$(cd "$1" && pwd)
version=$2
revision=$(git rev-parse HEAD)
client_platform
asset="bluegreen-$os-$arch"
tmp=$(mktemp -d "${RUNNER_TEMP:-/tmp}/bluegreen-client.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/home" "$tmp/project"
download_release_asset() {
    [[ "$1" == "$version" ]] || die "Unexpected test version"
    cp "$assets/$2" "$3"
}
# Any accidental invocation of server-only provisioning fails the test.
install_docker() { die "Client invoked Docker bootstrap"; }
install_ssh() { die "Client invoked SSH bootstrap"; }
server_platform() { die "Client invoked server platform detection"; }
apt_install() { die "Client invoked package installation"; }
cd "$tmp/project"
HOME="$tmp/home" main --client --version "$version"
binary="$tmp/home/.local/bin/bluegreen"
[[ -x "$binary" && ! -L "$binary" ]]
[[ "$(file_owner "$binary")" == "$EUID" && "$(file_mode "$binary")" == 755 ]]
[[ "$("$binary" version)" == "bluegreen $version ($revision)" ]]
[[ -z "$(ls -A "$tmp/project")" ]]
before=$(checksum "$binary")
HOME="$tmp/home" main --client --version "$version"
[[ "$(checksum "$binary")" == "$before" ]]
"$binary" init --dir "$tmp/project"
test -f "$tmp/project/deploy/bluegreen.yml"
test -f "$tmp/project/deploy/compose.yml"
test -f "$tmp/project/.env.example"
grep -Fq "$revision" "$tmp/project/.github/workflows/release.yml"
grep -Fq "$revision" "$tmp/project/.github/workflows/blue-green.yml"
printf 'Native client installation and project scaffold passed on %s/%s.\n' "$os" "$arch"
