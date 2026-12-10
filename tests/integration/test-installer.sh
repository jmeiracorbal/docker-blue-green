#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# Exercise production verification functions, not a second installer.
# No host package changes, release publication or root privileges.
installer_path="$PWD/installer.sh"
source "$installer_path"
tmp=$(mktemp -d "${RUNNER_TEMP:-/tmp}/bluegreen-installer-test.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
expect_failure() {
    if ( "$@" ); then
        printf "Unexpected success: %s\n" "$1" >&2
        exit 1
    fi
}
cd "$tmp"
printf 'amd64 fixture' > bluegreen-linux-amd64
printf 'arm64 fixture' > bluegreen-linux-arm64
sha256sum bluegreen-linux-amd64 bluegreen-linux-arm64 > SHA256SUMS
verify_asset SHA256SUMS bluegreen-linux-amd64 bluegreen-linux-amd64
verify_asset SHA256SUMS bluegreen-linux-arm64 bluegreen-linux-arm64
cp SHA256SUMS original
printf 'tampered' >> bluegreen-linux-arm64
expect_failure verify_asset SHA256SUMS bluegreen-linux-arm64 bluegreen-linux-arm64
printf 'arm64 fixture' > bluegreen-linux-arm64
cat original >> SHA256SUMS
expect_failure verify_asset SHA256SUMS bluegreen-linux-amd64 bluegreen-linux-amd64
grep 'bluegreen-linux-arm64$' original > SHA256SUMS
expect_failure verify_asset SHA256SUMS bluegreen-linux-amd64 bluegreen-linux-amd64
sed 's/  bluegreen-linux-amd64/ bluegreen-linux-amd64/' original > SHA256SUMS
expect_failure verify_asset SHA256SUMS bluegreen-linux-amd64 bluegreen-linux-amd64
cp original SHA256SUMS
mv bluegreen-linux-amd64 original-binary
ln -s original-binary bluegreen-linux-amd64
expect_failure verify_asset SHA256SUMS bluegreen-linux-amd64 bluegreen-linux-amd64
rm bluegreen-linux-amd64
mv original-binary bluegreen-linux-amd64
test "$(resolve_release v1.2.3)" = v1.2.3
test "$(resolve_release v1.2.3-rc.1)" = v1.2.3-rc.1
expect_failure resolve_release main
expect_failure resolve_release ../v1.2.3
# Replace network I/O in this test process only; verify redirect parsing.
fetch() { printf "%s" "$RELEASES/tag/v2.0.0"; }
test "$(resolve_release "")" = v2.0.0
fetch() { printf "%s" "https://example.invalid/tag/v2.0.0"; }
expect_failure resolve_release ""
# Stable selection must never follow a prerelease redirect.
fetch() { printf '%s' "$RELEASES/tag/v2.0.0-beta.1"; }
expect_failure resolve_release ""
# Resolve the latest publication, not the largest version or first page.
fetch() {
    case "${*: -1}" in
        "$RELEASE_API?per_page=100&page=1")
            jq -n '[
                {tag_name:"v9.0.0",draft:false,prerelease:false,published_at:"2026-12-01T00:00:00Z"},
                {tag_name:"v9.0.0-beta.1",draft:true,prerelease:true,published_at:"2026-12-07T00:00:00Z"},
                {tag_name:"v8.0.0-beta.1",draft:false,prerelease:true,published_at:"2026-12-02T00:00:00Z"}
            ] + [range(97) | {tag_name:"v1.0.0",draft:false,prerelease:false,published_at:"2026-01-01T00:00:00Z"}]' ;;
        "$RELEASE_API?per_page=100&page=2")
            printf '%s' '[{"tag_name":"v2.0.0-rc.2","draft":false,"prerelease":true,"published_at":"2026-12-03T00:00:00Z"}]' ;;
        *) return 1 ;;
    esac
}
test "$(resolve_release "" 1)" = v2.0.0-rc.2
expect_failure resolve_release v1.2.3 1
fetch() { printf '%s' '[{"tag_name":"v2.0.0","draft":false,"prerelease":false,"published_at":"2026-12-03T00:00:00Z"}]'; }
expect_failure resolve_release "" 1
fetch() { printf '%s' '{"message":"API rate limit exceeded"}'; }
expect_failure resolve_release "" 1
fetch() { return 1; }
expect_failure resolve_release "" 1

# Test the real stdin entry point with nounset enabled, not just sourced functions.
help=$(cat "$installer_path" | bash -s -- --help)
grep -Fq -- '--canary | --version TAG' <<< "$help"
if output=$(cat "$installer_path" | bash -s -- --canary --version v1.2.3 2>&1); then
    echo "Piped installer accepted conflicting release flags" >&2
    exit 1
fi
grep -Fq -- '--canary and --version are mutually exclusive' <<< "$output"
printf 'Installer integrity, release selection and pipe entry-point checks passed.\n'

expect_failure main
expect_failure main --client --server
expect_failure main --client --project forbidden

expect_failure main --client --external-openbao https://bao.example.invalid
