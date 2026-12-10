#!/usr/bin/env bash
# Blue-Green client and Linux server installer. Provisioning belongs to Go.
set -euo pipefail
export LC_ALL=C
umask 077

readonly RELEASES="https://github.com/jmeiracorbal/docker-blue-green/releases"
readonly RELEASE_API="https://api.github.com/repos/jmeiracorbal/docker-blue-green/releases"
readonly VERSION_PATTERN='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$'
readonly DOCKER_FINGERPRINT="9DC858229FC7DD38854AE2D88D81803C0EBFCD88"

die() { printf '%s\n' "Error: $*" >&2; exit 1; }

usage() {
    cat <<'HELP'
Usage: bash installer.sh --client [--canary | --version TAG]
       sudo bash installer.sh --server [--canary | --version TAG]
         [--user NAME] [--project NAME] [--public-key-file FILE] [--acme-email EMAIL]
         [--openbao-domain HOST | --external-openbao HTTPS_ORIGIN]
         [--recovery-file FILE | --admin-token-file FILE] [--writer-file FILE]

Choose exactly one mode. Client installs the CLI in ~/.local/bin without sudo,
on Linux (including WSL) or macOS. It does not configure a server or modify
a repository. Server mode requires root, supported Linux and systemd.
Server mode asks for missing deployment configuration.
Managed OpenBao is the default; --external-openbao selects an existing
HTTPS instance instead. Host selection precedes credential provisioning.
Managed initialization requires an administrator-controlled recovery file;
external enrollment requires a protected administrator token file.
Use one dedicated deployment account per host. Only its SSH public key
is required; never supply the private key. Docker access is root-equivalent.
The first project requires an ACME email; later projects reuse shared Edge.
Without a release flag, select the latest published stable release.
--canary selects the most recently published prerelease (alpha, beta or RC).
--version TAG selects an exact published release. These flags are exclusive.
Canary lookup requires jq: install it beforehand for client mode;
server mode installs it from APT if missing.
Existing Docker installations and project configuration are preserved.
HELP
}

fetch() {
    curl --fail --silent --show-error --location --proto "=https" --proto-redir "=https" --connect-timeout 15 --max-time 300 "$@"
}

# Release downloads are separate from operating-system repository downloads.
download_release_asset() {
    local version=$1 name=$2 destination=$3
    fetch --output "$destination" "$RELEASES/download/$version/$name"
}

latest_canary() {
    local page=1 response count candidate published tag newest_date= newest_tag=
    # GitHub orders its releases by creation time, not necessarily publication
    # time. Compare published_at across every page; never include drafts.
    while :; do
        response=$(fetch --header 'Accept: application/vnd.github+json' \
            "$RELEASE_API?per_page=100&page=$page") || die "Could not retrieve published prereleases"
        count=$(jq -er 'if type == "array" then length else error("Expected a release array") end' <<< "$response") ||
            die "Invalid GitHub release response"
        candidate=$(jq -r '
            map(select(.draft == false and .prerelease == true
                       and (.published_at | type == "string")))
            | max_by([.published_at, .tag_name])
            | if . == null then empty else [.published_at, .tag_name] | @tsv end
        ' <<< "$response") || die "Invalid GitHub prerelease response"
        if [[ -n "$candidate" ]]; then
            IFS=$'\t' read -r published tag <<< "$candidate"
            [[ "$published" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ &&
                "$tag" =~ $VERSION_PATTERN && "$tag" == *-* ]] ||
                die "Invalid published prerelease identity"
            if [[ "$published" > "$newest_date" ||
                  ( "$published" == "$newest_date" && "$tag" > "$newest_tag" ) ]]; then
                newest_date=$published
                newest_tag=$tag
            fi
        fi
        (( count < 100 )) && break
        ((page+=1))
    done
    [[ -n "$newest_tag" ]] || die "No published prerelease found"
    printf '%s\n' "$newest_tag"
}

resolve_release() {
    local requested=$1 canary=${2:-0} url
    if [[ -n "$requested" && "$canary" == 1 ]]; then
        die "--canary and --version are mutually exclusive"
    fi
    if [[ "$canary" == 1 ]]; then
        requested=$(latest_canary)
    elif [[ -z "$requested" ]]; then
        url=$(fetch --output /dev/null --write-out "%{url_effective}" "$RELEASES/latest")
        [[ "$url" == "$RELEASES/tag/"* ]] || die "No published stable release found"
        requested=${url#"$RELEASES/tag/"}
        [[ "$requested" != *-* ]] || die "The latest release is not a stable version"
    fi
    [[ "$requested" =~ $VERSION_PATTERN ]] || die "Invalid release tag: $requested"
    printf "%s\n" "$requested"
}

verify_asset() {
    local manifest=$1 binary=$2 name=$3 line
    case "$name" in
        bluegreen-linux-amd64|bluegreen-linux-arm64|bluegreen-darwin-amd64|bluegreen-darwin-arm64) ;;
        *) die "Invalid asset name" ;;
    esac
    [[ "$(basename "$binary")" == "$name" && -f "$binary" && ! -L "$binary" ]] || die "Missing binary"
    # Exactly one entry for the selected asset; do not pass arbitrary paths
    # from a downloaded manifest to sha256sum.
    line=$(awk -v name="$name" '$2 == name {print; count++} END {if (count != 1) exit 1}' "$manifest") || die "Missing or duplicate checksum entry"
    [[ "$line" =~ ^[0-9a-f]{64}\ \ $name$ ]] || die "Malformed checksum entry"
    local actual
    actual=$(checksum "$binary") || die "Binary integrity check failed"
    [[ "$actual" == "${line%% *}" ]] || die "Binary integrity check failed"
}

checksum() {
    case "$(uname -s)" in
        Linux) sha256sum "$1" | awk '{print $1}' ;;
        Darwin) shasum -a 256 "$1" | awk '{print $1}' ;;
        *) die "Unsupported checksum platform" ;;
    esac
}

file_owner() {
    case "$(uname -s)" in
        Linux) stat -c '%u' "$1" ;;
        Darwin) stat -f '%u' "$1" ;;
    esac
}

file_mode() {
    case "$(uname -s)" in
        Linux) stat -c '%a' "$1" ;;
        Darwin) stat -f '%Lp' "$1" ;;
    esac
}

client_platform() {
    case "$(uname -s)" in
        Linux) distro=linux; os=linux ;;
        Darwin) distro=macOS; os=darwin ;;
        *) die "Client requires Linux (including WSL) or macOS" ;;
    esac
    case "$(uname -m)" in
        x86_64) arch=amd64 ;;
        aarch64|arm64) arch=arm64 ;;
        *) die "Unsupported client architecture" ;;
    esac
}

server_platform() {
    [[ "$(uname -s)" == Linux ]] || die "Linux is required for server mode"
    if uname -r | grep -qi microsoft; then die "WSL is supported in client mode only"; fi
    os=linux
    # /etc/os-release is the operating system's own trusted configuration.
    [[ -r /etc/os-release ]] || die "Missing /etc/os-release"
    # shellcheck disable=SC1091
    . /etc/os-release
    case "${ID:-}:${VERSION_CODENAME:-}" in
        debian:bookworm|debian:trixie|ubuntu:jammy|ubuntu:noble) ;;
        *) die "Supported systems: Debian 12/13 and Ubuntu 22.04/24.04 LTS" ;;
    esac
    distro=$ID
    codename=$VERSION_CODENAME
    arch=$(dpkg --print-architecture)
    case "$arch:$(uname -m)" in
        amd64:x86_64|arm64:aarch64) ;;
        *) die "Unsupported architecture: $arch" ;;
    esac
    [[ "$(ps -p 1 -o comm=)" == systemd ]] || die "A systemd Linux host is required"
}

package_installed() {
    [[ "$(dpkg-query -W -f='${db:Status-Status}' "$1" 2>/dev/null || true)" == installed ]]
}

apt_install() {
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-remove --no-upgrade "$@"
}

# Stage on the destination filesystem and publish without replacing a file.
# The same operation installs trusted APT metadata and the verified binary.
install_managed_file() (
    local source=$1 target=$2 mode=$3 staged
    if [[ -e "$target" || -L "$target" ]]; then
        [[ -f "$target" && ! -L "$target" && "$(file_owner "$target")" == "$EUID" ]] &&
            cmp -s "$source" "$target" || die "Existing file differs or is unsafe: $target"
        return
    fi
    staged=$(mktemp "$(dirname "$target")/.bluegreen-install.XXXXXXXX")
    trap 'rm -f -- "$staged"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    install -m "$mode" "$source" "$staged"
    ln "$staged" "$target" || die "Could not install without replacing an existing file: $target"
)

install_docker() {
    local pkg
    if command -v docker >/dev/null; then
        docker --context default info >/dev/null || die "Existing Docker daemon is unavailable; refusing to replace it"
        docker --context default compose version >/dev/null || die "Existing Docker requires Compose v2; refusing to replace its package set"
        return
    fi
    # Do not uninstall conflicting packages or adopt an unmanaged runtime.
    for pkg in docker.io docker-compose docker-compose-v2 docker-doc docker-buildx podman-docker containerd runc; do
        if package_installed "$pkg"; then die "Existing runtime package $pkg requires explicit administration"; fi
    done
    [[ ! -e /var/lib/docker && ! -e /var/lib/containerd ]] || die "Existing Docker data requires explicit administration"
    apt-get update
    apt_install ca-certificates curl gnupg
    fetch --output "$work/docker.asc" "https://download.docker.com/linux/$distro/gpg"
    install -d -m 0700 "$work/gnupg"
    fingerprint=$(gpg --homedir "$work/gnupg" --batch --show-keys --with-colons "$work/docker.asc" | awk -F: '$1=="pub"{n++} $1=="fpr" && n==1 && !seen{print $10;seen=1} END{if(n!=1)exit 1}')
    [[ "$fingerprint" == "$DOCKER_FINGERPRINT" ]] || die "Unexpected Docker repository signing key"
    install -d -m 0755 /etc/apt/keyrings
    install_managed_file "$work/docker.asc" /etc/apt/keyrings/docker.asc 0644
    printf "Types: deb\nURIs: https://download.docker.com/linux/%s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: /etc/apt/keyrings/docker.asc\n" "$distro" "$codename" "$arch" > "$work/docker.sources"
    install_managed_file "$work/docker.sources" /etc/apt/sources.list.d/docker.sources 0644
    apt-get update
    apt_install docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
    systemctl enable --now docker.service
    docker --context default info >/dev/null
    docker --context default compose version >/dev/null
}

install_ssh() {
    if ! package_installed openssh-server; then
        apt-get update
        apt_install openssh-server
        if ! systemctl is-active --quiet ssh.service && ! systemctl is-active --quiet ssh.socket; then
            systemctl enable --now ssh.service
        fi
    fi
    if ! systemctl is-active --quiet ssh.service && ! systemctl is-active --quiet ssh.socket; then
        die "Existing SSH service or socket is not active; refusing to change its policy"
    fi
    # Socket activation can leave ssh.service inactive until the first
    # connection. Its RuntimeDirectory=sshd is not created by ssh.socket.
    # Prepare the standard ephemeral privilege-separation directory before
    # testing sshd, without changing the SSH service or authentication policy.
    if [[ -L /run/sshd ]]; then
        die "Unsafe SSH privilege-separation directory"
    fi
    if [[ ! -e /run/sshd ]]; then
        install -d -o root -g root -m 0755 /run/sshd
    fi
    [[ -d /run/sshd && "$(stat -c '%u' /run/sshd)" == 0 ]] ||
        die "Unsafe SSH privilege-separation directory"
    local mode
    mode=$(stat -c '%a' /run/sshd)
    (( (8#$mode & 0022) == 0 )) ||
        die "SSH privilege-separation directory must not be writable by group or others"
    /usr/sbin/sshd -t
}

check_installed_binary() {
    local source=$1 target=$2
    if [[ -e "$target" || -L "$target" ]]; then
        [[ -f "$target" && ! -L "$target" && "$(file_owner "$target")" == "$EUID" ]] || die "Unsafe existing binary: $target"
        [[ "$(file_mode "$target")" == 755 ]] || die "Unexpected binary permissions"
        cmp -s "$source" "$target" || die "A different Blue-Green binary is installed; select its release or perform an explicit upgrade"
    fi
}

has_terminal() {
    ( : </dev/tty ) 2>/dev/null
}

ask() {
    local prompt=$1 default=${2:-} answer
    has_terminal || die "Missing configuration; provide the corresponding command-line argument"
    if [[ -n "$default" ]]; then
        printf "%s [%s]: " "$prompt" "$default" >/dev/tty
    else
        printf "%s: " "$prompt" >/dev/tty
    fi
    IFS= read -r answer </dev/tty || die "Interactive input ended"
    printf "%s" "${answer:-$default}"
}

main() (
    local mode= version= canary=0 account= project= key= email= external_openbao= openbao_domain= openbao_mode= recovery_file= admin_token_file= writer_file= distro codename os arch work asset identity prefix fingerprint target
    while (($#)); do
        case "$1" in
            -h|--help) usage; return ;;
            --client|--server)
                [[ -z "$mode" ]] || die "Choose exactly one installation mode"
                mode=${1#--}; shift ;;
            --canary) canary=1; shift ;;
            --version|--user|--project|--public-key-file|--acme-email|--external-openbao|--openbao-domain|--recovery-file|--admin-token-file|--writer-file)
                [[ $# -ge 2 && -n "$2" && "$2" != --* ]] || die "Missing value for $1"
                case "$1" in
                    --version) version=$2 ;;
                    --user) account=$2 ;;
                    --project) project=$2 ;;
                    --public-key-file) key=$2 ;;
                    --acme-email) email=$2 ;;
                    --external-openbao) external_openbao=$2 ;;
                    --openbao-domain) openbao_domain=$2 ;;
                    --recovery-file) recovery_file=$2 ;;
                    --admin-token-file) admin_token_file=$2 ;;
                    --writer-file) writer_file=$2 ;;
                esac
                shift 2 ;;
            *) die "Unknown argument: $1" ;;
        esac
    done
    [[ "$canary" == 0 || -z "$version" ]] || die "--canary and --version are mutually exclusive"
    [[ -z "$version" || "$version" =~ $VERSION_PATTERN ]] || die "Invalid release tag: $version"
    [[ -n "$mode" ]] || die "Specify --client or --server"
    if [[ "$mode" == client ]]; then
        [[ "$EUID" -ne 0 ]] || die "Run client installation as your normal user, without sudo"
        [[ -z "$account$project$key$email$external_openbao$openbao_domain$recovery_file$admin_token_file$writer_file" ]] || die "Server configuration flags require --server"
        client_platform
        [[ "${HOME:-}" == /* && -d "$HOME" && "$(file_owner "$HOME")" == "$EUID" ]] || die "A user-owned home directory is required"
        target="$HOME/.local/bin/bluegreen"
        if [[ "$canary" == 1 ]]; then
            command -v jq >/dev/null || die "jq is required for client canary selection"
        fi
    else
        [[ "$EUID" -eq 0 ]] || die "Run server installation using sudo or as root"
        export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
        server_platform
        unset DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG
        target=/usr/local/bin/bluegreen
    fi
    command -v curl >/dev/null || die "curl is required to download release assets"
    case "$os" in
        linux) command -v sha256sum >/dev/null || die "sha256sum is required" ;;
        darwin) command -v shasum >/dev/null || die "shasum is required" ;;
    esac
    if [[ "$mode" == server ]]; then
        [[ -z "$external_openbao" || -z "$openbao_domain" ]] || die "Choose managed or external OpenBao"
        if [[ -z "$external_openbao$openbao_domain" ]] && has_terminal; then
            openbao_mode=$(ask "OpenBao configuration (managed/external)" managed)
            case "$openbao_mode" in
                managed) ;;
                external) external_openbao=$(ask "External OpenBao HTTPS origin") ;;
                *) die "Select managed or external OpenBao" ;;
            esac
        fi
        [[ -z "$recovery_file" || -z "$admin_token_file" ]] || die "Choose exactly one administrator credential file"
        if [[ -n "$external_openbao" ]]; then
            [[ "$external_openbao" == https://* ]] || die "External OpenBao requires HTTPS"
            [[ -z "$recovery_file" ]] || die "External OpenBao requires an administrator token file"
            [[ -n "$admin_token_file" ]] || admin_token_file=$(ask "Absolute path to the protected OpenBao administrator token file")
        else
            [[ -n "$openbao_domain" ]] || openbao_domain=$(ask "Managed OpenBao DNS hostname")
            [[ "$openbao_domain" =~ ^[a-z0-9][a-z0-9.-]*\.[a-z0-9]+$ && "$openbao_domain" != *..* ]] || die "Invalid OpenBao DNS hostname"
            if [[ -z "$recovery_file$admin_token_file" ]]; then
                recovery_file=$(ask "Absolute path to administrator recovery file (new or existing)")
            fi
        fi
        if [[ -n "$recovery_file" ]]; then
            [[ "$recovery_file" == /* ]] || die "Recovery file requires an absolute path"
        else
            [[ "$admin_token_file" == /* && -f "$admin_token_file" ]] || die "Administrator token file requires an existing absolute path"
        fi
        [[ -n "$account" ]] || account=$(ask "Deployment account" deploy)
        [[ -n "$project" ]] || project=$(ask "Project identifier")
        [[ -n "$key" ]] || key=$(ask "Path to the CI Ed25519 public key")
        [[ "$account" =~ ^[a-z_][a-z0-9_-]{0,30}$ && "$account" != root ]] || die "Invalid deployment account"
        [[ "$project" =~ ^[a-z][a-z0-9_-]{0,62}$ && "$project" != edge && "$project" != bluegreen-openbao ]] || die "Invalid project identifier"
        if [[ -z "$writer_file" ]]; then
            local custody_file=${recovery_file:-$admin_token_file}
            writer_file="${custody_file%/*}/$project-writer.json"
        fi
        [[ "$writer_file" == /* && "$writer_file" != "$recovery_file" && "$writer_file" != "$admin_token_file" ]] || die "Writer credential needs a separate absolute path"
        [[ -f "$key" && -r "$key" ]] || die "SSH public key file is required"
        key=$(realpath -- "$key")
        if [[ -z "$email" ]] && has_terminal; then email=$(ask "ACME email (leave empty only if Edge is already configured)"); fi
        if [[ -n "$email" ]]; then [[ "$email" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$ ]] || die "Invalid ACME email"; fi
        # Serialize host bootstrap, including package and executable installation.
        # Never change permissions of the system-wide /run/lock directory.
        local lock_dir=/run/bluegreen-installer
        [[ ! -L "$lock_dir" ]] || die "Unsafe installer lock directory"
        install -d -m 0700 "$lock_dir"
        [[ -d "$lock_dir" && "$(stat -c "%u:%a" "$lock_dir")" == 0:700 ]] || die "Unsafe installer lock directory"
        exec 9>"$lock_dir/lock"
        flock -n 9 || die "Another Blue-Green installer is running"
        if [[ "$canary" == 1 ]] && ! command -v jq >/dev/null; then
            apt-get update
            apt_install jq
        fi
    fi
    version=$(resolve_release "$version" "$canary")
    asset="bluegreen-$os-$arch"
    work=$(mktemp -d /tmp/bluegreen-install.XXXXXXXX)
    trap 'rm -rf -- "$work"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    download_release_asset "$version" "$asset" "$work/$asset"
    download_release_asset "$version" SHA256SUMS "$work/SHA256SUMS"
    verify_asset "$work/SHA256SUMS" "$work/$asset" "$asset"
    chmod 0700 "$work/$asset"
    identity=$("$work/$asset" version)
    prefix="bluegreen $version "
    [[ "$identity" == "$prefix"* && "${identity#"$prefix"}" =~ ^\([0-9a-f]{40}\)$ ]] || die "Binary version does not match the selected release"
    printf "Installing %s on %s/%s\n" "$identity" "$distro" "$arch"
    check_installed_binary "$work/$asset" "$target"
    if [[ "$mode" == client ]]; then
        local directory
        for directory in "$HOME/.local" "$HOME/.local/bin"; do
            if [[ ! -e "$directory" && ! -L "$directory" ]]; then
                mkdir -m 0755 "$directory"
            fi
            [[ -d "$directory" && ! -L "$directory" && "$(file_owner "$directory")" == "$EUID" ]] ||
                die "Unsafe client directory: $directory"
        done
        install_managed_file "$work/$asset" "$target" 0755
        printf 'Client CLI installed at %s\n' "$target"
        case ":$PATH:" in
            *":$HOME/.local/bin:"*) ;;
            *) printf '%s\n' 'Add $HOME/.local/bin to your shell PATH before using bluegreen.' ;;
        esac
        printf '%s\n' 'Run bluegreen init and bluegreen configure from your application repository.'
        return
    fi
    install_docker
    install_ssh
    install -d -m 0755 /usr/local/bin
    install_managed_file "$work/$asset" "$target" 0755
    /usr/local/bin/bluegreen server setup --user "$account" --public-key-file "$key"
    local -a args=(server project --project "$project")
    [[ -z "$email" ]] || args+=(--acme-email "$email")
    runuser -u "$account" -- /usr/local/bin/bluegreen "${args[@]}"
    local -a bao_args=(server openbao bootstrap --project "$project" --user "$account" --writer-file "$writer_file")
    [[ -z "$openbao_domain" ]] || bao_args+=(--openbao-domain "$openbao_domain")
    [[ -z "$external_openbao" ]] || bao_args+=(--external-openbao "$external_openbao")
    [[ -z "$recovery_file" ]] || bao_args+=(--recovery-file "$recovery_file")
    [[ -z "$admin_token_file" ]] || bao_args+=(--admin-token-file "$admin_token_file")
    /usr/local/bin/bluegreen "${bao_args[@]}"
    printf "Blue-Green host infrastructure and OpenBao identities are prepared for %s (deployment account: %s).\n" "$project" "$account"
    printf "%s\n" "Keep the recovery material offline. Configure application values, DNS and GitHub repository secrets separately."
)

if [[ -z "${BASH_SOURCE[0]:-}" || "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
