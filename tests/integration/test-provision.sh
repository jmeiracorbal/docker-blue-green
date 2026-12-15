#!/usr/bin/env bash
# Full installer acceptance test. Only run on disposable GitHub-hosted VMs.
set -euo pipefail

[[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_ENVIRONMENT:-}" == github-hosted ]] || {
    echo "This test requires a disposable GitHub-hosted runner" >&2
    exit 1
}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
script="$root/tests/integration/test-provision.sh"

# Substitute only the unreleased GitHub assets. The production installer
# performs its real platform, package, integrity, SSH and provisioning steps.
if [[ "${1:-}" == --execute-installer ]]; then
    [[ "$EUID" == 0 && $# -ge 3 ]] || exit 1
    assets=$2
    shift 2
    source "$root/installer.sh"
    download_release_asset() {
        local version=$1 name=$2 destination=$3
        [[ "$version" == v0.0.0-ci || "$version" == v0.0.1-ci ]] || die "Unexpected fixture release"
        cp -- "$assets/$name" "$destination"
    }
    main "$@"
    exit
fi

[[ $# == 0 && "$EUID" != 0 ]] || exit 1
account=bluegreen-provision-ci
binary=/usr/local/bin/bluegreen
home="/home/$account"
base="$home/.local/share/docker-blue-green"
if getent passwd "$account" >/dev/null || [[ -e "$binary" || -L "$binary" ]] || sudo test -e /var/lib/bluegreen/openbao || sudo test -e /etc/bluegreen/openbao-host || sudo test -e /etc/bluegreen/server.json; then
    echo "Refusing to overwrite an existing account or engine" >&2
    exit 1
fi
# The hosted runner image contains Docker. Remove only its preinstalled
# runtime on this disposable machine to exercise the real APT bootstrap.
# No user/production server runs this script.
if command -v docker >/dev/null; then
    [[ -z "$(docker ps -aq)" && -z "$(docker volume ls -q)" ]] || {
        echo "Refusing to reset a runner with containers or volumes" >&2
        exit 1
    }
fi
[[ -z "${SSH_CONNECTION:-}" ]] || exit 1
tmp=$(mktemp -d "$RUNNER_TEMP/bluegreen-provision.XXXXXXXX")
recovery_dir=$(sudo mktemp -d /root/bluegreen-recovery-ci.XXXXXXXX)
recovery="$recovery_dir/recovery.json"
cp /etc/hosts "$tmp/hosts.original"
cleanup() {
    local result=$?
    trap - EXIT
    if (( result != 0 )); then
        echo "Provisioning failed (exit $result); systemd diagnostics:" >&2
        for project in first second; do
            for unit in "bluegreen-openbao-$project.service" "bluegreen-secrets-$project.timer"; do
                if sudo test -f "/etc/systemd/system/$unit"; then
                    sudo systemctl show "$unit" -p ActiveState -p SubState -p Result -p ExecMainStatus -p NRestarts >&2 || true
                    # This disposable runner holds only generated test identities.
                    sudo journalctl -u "$unit" --no-pager -n 40 >&2 || true
                fi
            done
        done
    fi
    for project in first second; do
        for unit in "bluegreen-secrets-$project.timer" "bluegreen-secrets-$project.service" "bluegreen-openbao-$project.service"; do
            if sudo test -f "/etc/systemd/system/$unit"; then
                if [[ "$unit" == bluegreen-secrets-*.service ]]; then
                    sudo systemctl stop "$unit" || result=1
                else
                    sudo systemctl disable --now "$unit" || result=1
                fi
                sudo rm -f -- "/etc/systemd/system/$unit" || result=1
            fi
        done
        sudo rm -rf -- "/etc/bluegreen/openbao/$project" || result=1
    done
    sudo systemctl daemon-reload || result=1
    if sudo test -f /var/lib/bluegreen/openbao/compose.yml; then
        sudo docker compose -f /var/lib/bluegreen/openbao/compose.yml down --remove-orphans || result=1
    fi
    if getent passwd "$account" >/dev/null; then
        if sudo test -f "$base/edge/compose.yml"; then
            sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" down --volumes --remove-orphans || result=1
        fi
        # SSH authentication creates a logind session and a per-user
        # systemd manager that can outlive the completed SSH command.
        # Terminate the dedicated test account's sessions before deleting it.
        local uid sessions attempt
        uid=$(id -u "$account")
        if sessions=$(loginctl list-users --no-legend); then
            if awk -v uid="$uid" '$1 == uid { found=1 } END { exit !found }' <<< "$sessions"; then
                sudo loginctl terminate-user "$uid" || result=1
            fi
        else
            result=1
        fi
        for attempt in {1..30}; do
            if ! sudo pgrep -u "$uid" >/dev/null; then
                break
            fi
            sleep 1
        done
        if sudo pgrep -u "$uid" >/dev/null; then
            echo "Test account still has running processes after session termination" >&2
            sudo ps -u "$uid" -o pid,ppid,stat,comm >&2
            result=1
        else
            sudo userdel -r "$account" || result=1
        fi
        if getent passwd "$account" >/dev/null || [[ -e "$home" ]]; then
            echo "Test account or home directory was not removed" >&2
            result=1
        fi
    fi
    sudo rm -rf -- "$recovery_dir" || result=1
    sudo rm -f -- /usr/local/bin/bluegreen-bao || result=1
    sudo rm -rf -- /var/lib/bluegreen/openbao /etc/bluegreen/openbao-host || result=1
    sudo rm -f -- /etc/bluegreen/server.json /etc/bluegreen/server.lock || result=1
    sudo rm -f -- "$binary" || result=1
    sudo cp "$tmp/hosts.original" /etc/hosts || result=1
    rm -rf -- "$tmp" || result=1
    exit "$result"
}
trap cleanup EXIT
printf "\n127.0.0.1 bao.localhost renamed.localhost conflict.localhost\n" | sudo tee -a /etc/hosts >/dev/null
for service in docker.socket docker.service containerd.service ssh.socket ssh.service; do
    if [[ "$(systemctl show -p LoadState --value "$service")" == loaded ]]; then
        sudo systemctl stop "$service"
    fi
done
packages=()
for pkg in docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin docker-ce-rootless-extras docker.io docker-compose docker-compose-v2 docker-doc docker-buildx podman-docker containerd runc moby-engine moby-cli moby-containerd moby-runc moby-buildx moby-compose openssh-server; do
    if [[ "$(dpkg-query -W -f='${db:Status-Status}' "$pkg" 2>/dev/null || true)" == installed ]]; then
        packages+=("$pkg")
    fi
done
if (("${#packages[@]}")); then
    sudo env DEBIAN_FRONTEND=noninteractive apt-get purge -y "${packages[@]}"
fi
sudo rm -rf /var/lib/docker /var/lib/containerd
sudo rm -f /etc/apt/sources.list.d/docker.list /etc/apt/sources.list.d/docker.sources /etc/apt/keyrings/docker.asc
hash -r
! command -v docker >/dev/null
test ! -e /var/lib/docker
test ! -e /var/lib/containerd
test "$(dpkg-query -W -f='${db:Status-Status}' openssh-server 2>/dev/null || true)" != installed

version=v0.0.0-ci
revision=$(git -C "$root" rev-parse HEAD)
arch=$(dpkg --print-architecture)
asset=bluegreen-linux-$arch
bash "$root/scripts/build-release.sh" "$version" "$tmp/release"
ssh-keygen -q -t ed25519 -N "" -f "$tmp/ci-key"
# Prepare a local consumer without declaring a backend before the server exists.
consumer="$tmp/consumer"
mkdir "$consumer"
"$tmp/release/$asset" init --dir "$consumer"
# The developer supplies the real service healthcheck and ingress contract.
cp "$root/tests/fixtures/openbao-demo/deploy/compose.yml" "$consumer/deploy/compose.yml"
printf '%s\n' APP_TOKEN= > "$tmp/declaration.env"
install_release() {
    local assets=$1 selected=$2
    shift 2
    sudo --preserve-env=GITHUB_ACTIONS,RUNNER_ENVIRONMENT bash "$script" --execute-installer "$assets" \
        --server --version "$selected" --user "$account" \
        --public-key-file "$tmp/ci-key.pub" --recovery-file "$recovery" --openbao-domain bao.localhost "$@" </dev/null
}
expect_error() {
    local message=$1 output
    shift
    if output=$("$@" 2>&1); then
        echo "Unexpected installer success" >&2
        exit 1
    fi
    printf '%s\n' "$output"
    grep -Fq "$message" <<< "$output"
}

# A corrupt binary must fail before installing packages or creating accounts.
cp -a "$tmp/release" "$tmp/corrupt"
printf 'corrupt' >> "$tmp/corrupt/$asset"
expect_error "Binary integrity check failed" install_release "$tmp/corrupt" "$version" --acme-email ci@example.invalid
! command -v docker >/dev/null
! getent passwd "$account" >/dev/null
test ! -e "$binary"

# Interrupt the first provisioning at a real configuration boundary: after
# packages, verified binary and account exist, but before Edge is established.
expect_error "Edge requires CADDY_ACME_EMAIL" install_release "$tmp/release" "$version"
test -x "$binary"
expect_error "configure the Blue-Green server before inviting projects" sudo "$binary" server invite first
sudo test ! -e "$base/first"
expect_error "run this command as the dedicated deployment account" sudo "$binary" --internal-server-worker project forbidden
sudo test ! -e "$base/forbidden"
docker --version
sudo docker info >/dev/null
sudo "$binary" version --require-revision "$revision"
# The installer must validate SSH even on a socket-activated host, before
# the first authenticated connection has started ssh.service.
sudo test -d /run/sshd
test "$(sudo stat -c '%u' /run/sshd)" = 0
sudo /usr/sbin/sshd -t
# Rerun the same installer against the partially prepared machine.
install_release "$tmp/release" "$version" --acme-email ci@example.invalid
test "$(sudo stat -c '%u:%a' "$binary")" = 0:755
test "$(sudo stat -c '%U:%a' "$home/.ssh/authorized_keys")" = "$account:600"
test "$(sudo cat "$home/.ssh/authorized_keys" | wc -l)" = 1

# The default shared OpenBao starts on loopback with persistent Raft storage,
# a trusted dedicated CA, initialized and unsealed with operator custody.
bao_root=/var/lib/bluegreen/openbao
bao_id=$(sudo docker compose -f "$bao_root/compose.yml" ps -q openbao)
[[ -n "$bao_id" ]]
health=$(sudo curl --silent --show-error --cacert "$bao_root/tls/ca.pem" https://127.0.0.1:8200/v1/sys/health)
jq -e '.initialized == true and .sealed == false' <<< "$health"
test "$(sudo stat -c '%u:%a' "$recovery")" = 0:600
sudo test ! -e "$base/first"
sudo test ! -e /etc/bluegreen/openbao-host/projects
first_code=$(sudo "$binary" server invite first | sed -n 's/^Connection code: //p')
[[ "$first_code" == bg1.* ]]
test "$(sudo stat -c '%u:%a' /etc/bluegreen)" = 0:755
test "$(sudo stat -c '%u:%a' /etc/bluegreen/openbao)" = 0:755
test "$(sudo stat -c '%u:%G:%a' /etc/bluegreen/openbao/first)" = "0:$(id -gn "$account"):750"
test "$(sudo stat -c '%u:%G:%a' /etc/bluegreen/openbao/first/proxy.hcl)" = "0:$(id -gn "$account"):640"
sudo systemctl is-active --quiet bluegreen-openbao-first.service
sudo systemctl is-active --quiet bluegreen-secrets-first.timer
test "$(sudo stat -c '%U:%a' /run/bluegreen/first/openbao.sock)" = "$account:600"
sudo test ! -e /etc/bluegreen/openbao/first/origin
test "$(sudo cat /etc/bluegreen/openbao/first/binding | wc -c)" = 64
sudo test ! -e /etc/bluegreen/openbao/first/client_origin
sudo test ! -e /etc/bluegreen/openbao-host/authorization.json
sudo runuser -u "$account" -- curl --silent --show-error --fail --unix-socket /run/bluegreen/first/openbao.sock http://openbao-proxy/v1/auth/token/lookup-self >/dev/null
test "$(sudo docker port "$bao_id" 8200/tcp)" = 127.0.0.1:8200
bao_ca=$(sudo sha256sum "$bao_root/tls/ca.pem")

# Preserve actual existing configuration, credentials and installed binary.
sudo runuser -u "$account" -- sh -c 'printf "%s\n" APP_MODE=production >> "$1"' sh "$base/first/.env"
before=$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")
install_release "$tmp/release" "$version" --acme-email ci@example.invalid
test "$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")" = "$before"
second_code=$(sudo "$binary" server invite second | sed -n 's/^Connection code: //p')
[[ "$second_code" == bg1.* ]]
test "$(sudo docker compose -f "$bao_root/compose.yml" ps -q openbao)" = "$bao_id"
test "$(sudo sha256sum "$bao_root/tls/ca.pem")" = "$bao_ca"
sudo systemctl is-active --quiet bluegreen-openbao-second.service
# The endpoint uses Caddy's locally trusted CA for the .localhost test domain.
edge_id=$(sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" ps -q caddy)
public_ca="$tmp/edge-ca.pem"
for attempt in {1..30}; do
    if sudo docker cp "$edge_id:/data/caddy/pki/authorities/local/root.crt" "$tmp/edge-ca.root.pem" >/dev/null 2>&1 &&
        sudo install -m 0644 -o "$(id -u)" -g "$(id -g)" "$tmp/edge-ca.root.pem" "$public_ca" &&
        curl --silent --cacert "$public_ca" --output /dev/null https://bao.localhost/v1/sys/health; then
        break
    fi
    sleep 1
done
test -s "$public_ca"
test "$(curl --silent --cacert "$public_ca" --output /dev/null --write-out '%{http_code}' https://bao.localhost/v1/sys/health)" = 404
# Test real one-use delivery and exact path validation, then import with no BAO credentials.
first_test_code=$(sudo "$binary" server invite first | sed -n 's/^Connection code: //p')
printf '%s\n%s\n' "$first_test_code" "$second_code" | sudo python3 "$root/tests/integration/test-openbao-enrollment.py" "$public_ca"
printf '%s\n' "$first_code" | SSL_CERT_FILE="$public_ca" "$binary" configure --dir "$consumer" --project first \
    --host app.localhost --service app --port 80 \
    --registry-host ghcr.io --registry-repository ci/first --registry-username ci \
    --connect --env-file "$tmp/declaration.env" --env-service app
"$binary" config check --dir "$consumer"
cp "$consumer/deploy/bluegreen.yml" "$tmp/contract.original"
if printf '%s\n' "$first_code" | SSL_CERT_FILE="$public_ca" "$binary" configure --dir "$consumer" --connect >/dev/null 2>&1; then
    echo "Invitation was reusable" >&2; exit 1
fi
printf '%s\n' APP_TOKEN=fixture-https-import > "$tmp/selected.env"
printf 'yes\n' | SSL_CERT_FILE="$public_ca" "$binary" secrets import --dir "$consumer" --env-file "$tmp/selected.env"
cmp "$consumer/deploy/bluegreen.yml" "$tmp/contract.original"
sudo runuser -u "$account" -- curl --silent --fail --unix-socket /run/bluegreen/first/openbao.sock http://openbao-proxy/v1/kv/data/projects/first/env/app >/dev/null
test ! -e "$consumer/.env"
# Project registration has already verified authenticated readiness. Both seeded
# objects must be readable through the real project's private socket.
sudo runuser -u "$account" -- curl --silent --show-error --fail --unix-socket /run/bluegreen/first/openbao.sock http://openbao-proxy/v1/kv/data/projects/first/env/backend >/dev/null
# Reconcile the entire host without changing identities, secret data or contracts.
enrollment_before=$(sudo sha256sum /etc/bluegreen/openbao-host/projects/{first,second}.json /etc/bluegreen/openbao/first/{role_id,secret_id,binding})
sudo "$binary" server configure --openbao-domain renamed.localhost --acme-email changed@example.invalid
test "$(sudo sha256sum /etc/bluegreen/openbao-host/projects/{first,second}.json /etc/bluegreen/openbao/first/{role_id,secret_id,binding})" = "$enrollment_before"
test "$(sudo docker compose -f "$bao_root/compose.yml" ps -q openbao)" = "$bao_id"
test "$(sudo sha256sum "$bao_root/tls/ca.pem")" = "$bao_ca"
sudo grep -q '^renamed.localhost {' "$base/edge/apps/bluegreen-openbao.caddy"
! sudo grep -q '^bao.localhost {' "$base/edge/apps/bluegreen-openbao.caddy"
sudo grep -q '^CADDY_ACME_EMAIL=changed@example.invalid
sudo cmp "$base/edge/.env" "$base/second/.env"
test "$(sudo stat -c '%U:%a' "$base/second/.env")" = "$account:600"
sudo test ! -e "$base/first/bluegreen"
sudo test ! -e "$base/second/bluegreen"

# Public legacy provisioning operations are not accepted.
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server project --project conflict --http-port 19080
expect_error "unknown server command" sudo "$binary" server setup --user "$account"
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server edge
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server authorize
expect_error "usage: bluegreen server openbao unseal" sudo runuser -u "$account" -- "$binary" server openbao ingress
# The writer role contains metadata only. Each SecretID is generated by OpenBao.
sudo jq -e '(.reader.secret_id | length > 0) and (.writer | has("secret_id") | not)' /etc/bluegreen/openbao-host/projects/first.json >/dev/null
sudo test ! -e "$base/conflict/.env"
test "$(sudo docker ps -q --filter label=com.docker.compose.project=bluegreen-edge | wc -l)" = 1
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy caddy validate --config /etc/caddy/Caddyfile
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy wget -qO- http://127.0.0.1:2019/config/ >/dev/null

# Verify actual key authentication and Docker access, not only file creation.
printf '127.0.0.1 %s\n' "$(sudo cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" > "$tmp/known_hosts"
ssh -i "$tmp/ci-key" -o UserKnownHostsFile="$tmp/known_hosts" -o StrictHostKeyChecking=yes \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    "$account@127.0.0.1" "$binary version --require-revision $revision && docker info >/dev/null"

# A different, correctly checksummed release is not an implicit upgrade.
mkdir "$tmp/other"
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.version=v0.0.1-ci -X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" \
    -o "$tmp/other/$asset" ./cmd/bluegreen)
(cd "$tmp/other" && sha256sum "$asset" > SHA256SUMS)
expect_error "A different Blue-Green binary is installed" install_release "$tmp/other" v0.0.1-ci --acme-email ci@example.invalid
test "$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")" = "$before"
echo "Full installer acceptance test passed on $(uname -m)"
 "$base/edge/.env"
sudo grep -q '^CADDY_ACME_EMAIL=changed@example.invalid
sudo cmp "$base/edge/.env" "$base/second/.env"
test "$(sudo stat -c '%U:%a' "$base/second/.env")" = "$account:600"
sudo test ! -e "$base/first/bluegreen"
sudo test ! -e "$base/second/bluegreen"

# Public legacy provisioning operations are not accepted.
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server project --project conflict --http-port 19080
expect_error "unknown server command" sudo "$binary" server setup --user "$account"
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server edge
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server authorize
expect_error "usage: bluegreen server openbao unseal" sudo runuser -u "$account" -- "$binary" server openbao ingress
# The writer role contains metadata only. Each SecretID is generated by OpenBao.
sudo jq -e '(.reader.secret_id | length > 0) and (.writer | has("secret_id") | not)' /etc/bluegreen/openbao-host/projects/first.json >/dev/null
sudo test ! -e "$base/conflict/.env"
test "$(sudo docker ps -q --filter label=com.docker.compose.project=bluegreen-edge | wc -l)" = 1
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy caddy validate --config /etc/caddy/Caddyfile
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy wget -qO- http://127.0.0.1:2019/config/ >/dev/null

# Verify actual key authentication and Docker access, not only file creation.
printf '127.0.0.1 %s\n' "$(sudo cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" > "$tmp/known_hosts"
ssh -i "$tmp/ci-key" -o UserKnownHostsFile="$tmp/known_hosts" -o StrictHostKeyChecking=yes \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    "$account@127.0.0.1" "$binary version --require-revision $revision && docker info >/dev/null"

# A different, correctly checksummed release is not an implicit upgrade.
mkdir "$tmp/other"
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.version=v0.0.1-ci -X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" \
    -o "$tmp/other/$asset" ./cmd/bluegreen)
(cd "$tmp/other" && sha256sum "$asset" > SHA256SUMS)
expect_error "A different Blue-Green binary is installed" install_release "$tmp/other" v0.0.1-ci --acme-email ci@example.invalid
test "$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")" = "$before"
echo "Full installer acceptance test passed on $(uname -m)"
 "$base/first/.env"
sudo grep -q '^APP_MODE=production
sudo cmp "$base/edge/.env" "$base/second/.env"
test "$(sudo stat -c '%U:%a' "$base/second/.env")" = "$account:600"
sudo test ! -e "$base/first/bluegreen"
sudo test ! -e "$base/second/bluegreen"

# Public legacy provisioning operations are not accepted.
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server project --project conflict --http-port 19080
expect_error "unknown server command" sudo "$binary" server setup --user "$account"
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server edge
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server authorize
expect_error "usage: bluegreen server openbao unseal" sudo runuser -u "$account" -- "$binary" server openbao ingress
# The writer role contains metadata only. Each SecretID is generated by OpenBao.
sudo jq -e '(.reader.secret_id | length > 0) and (.writer | has("secret_id") | not)' /etc/bluegreen/openbao-host/projects/first.json >/dev/null
sudo test ! -e "$base/conflict/.env"
test "$(sudo docker ps -q --filter label=com.docker.compose.project=bluegreen-edge | wc -l)" = 1
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy caddy validate --config /etc/caddy/Caddyfile
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy wget -qO- http://127.0.0.1:2019/config/ >/dev/null

# Verify actual key authentication and Docker access, not only file creation.
printf '127.0.0.1 %s\n' "$(sudo cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" > "$tmp/known_hosts"
ssh -i "$tmp/ci-key" -o UserKnownHostsFile="$tmp/known_hosts" -o StrictHostKeyChecking=yes \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    "$account@127.0.0.1" "$binary version --require-revision $revision && docker info >/dev/null"

# A different, correctly checksummed release is not an implicit upgrade.
mkdir "$tmp/other"
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.version=v0.0.1-ci -X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" \
    -o "$tmp/other/$asset" ./cmd/bluegreen)
(cd "$tmp/other" && sha256sum "$asset" > SHA256SUMS)
expect_error "A different Blue-Green binary is installed" install_release "$tmp/other" v0.0.1-ci --acme-email ci@example.invalid
test "$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")" = "$before"
echo "Full installer acceptance test passed on $(uname -m)"
 "$base/first/.env"
sudo systemctl is-active --quiet bluegreen-openbao-first.service
sudo systemctl is-active --quiet bluegreen-secrets-second.timer
sudo runuser -u "$account" -- curl --silent --fail --unix-socket /run/bluegreen/first/openbao.sock http://openbao-proxy/v1/kv/data/projects/first/env/app >/dev/null
new_code=$(sudo "$binary" server invite first | sed -n 's/^Connection code: //p')
printf '%s\n' "$new_code" | SSL_CERT_FILE="$public_ca" "$binary" configure --dir "$consumer" --connect
cmp "$consumer/deploy/bluegreen.yml" "$tmp/contract.original"
printf 'yes\n' | SSL_CERT_FILE="$public_ca" "$binary" secrets import --dir "$consumer" --env-file "$tmp/selected.env"
# An occupied application hostname must reject the entire transaction and restore all settings.
sudo runuser -u "$account" -- sh -c 'printf "%s\n" "conflict.localhost {" "    respond 200" "}" > "$1"' sh "$base/edge/apps/conflict.caddy"
expect_error "previous configuration restored" sudo "$binary" server configure --openbao-domain conflict.localhost --acme-email rollback@example.invalid
sudo rm "$base/edge/apps/conflict.caddy"
sudo jq -e '.applied.openbao_hostname == "renamed.localhost" and .applied.acme_email == "changed@example.invalid" and (has("pending") | not)' /etc/bluegreen/server.json >/dev/null
sudo grep -q '^renamed.localhost {' "$base/edge/apps/bluegreen-openbao.caddy"
sudo grep -q '^CADDY_ACME_EMAIL=changed@example.invalid
sudo cmp "$base/edge/.env" "$base/second/.env"
test "$(sudo stat -c '%U:%a' "$base/second/.env")" = "$account:600"
sudo test ! -e "$base/first/bluegreen"
sudo test ! -e "$base/second/bluegreen"

# Public legacy provisioning operations are not accepted.
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server project --project conflict --http-port 19080
expect_error "unknown server command" sudo "$binary" server setup --user "$account"
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server edge
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server authorize
expect_error "usage: bluegreen server openbao unseal" sudo runuser -u "$account" -- "$binary" server openbao ingress
# The writer role contains metadata only. Each SecretID is generated by OpenBao.
sudo jq -e '(.reader.secret_id | length > 0) and (.writer | has("secret_id") | not)' /etc/bluegreen/openbao-host/projects/first.json >/dev/null
sudo test ! -e "$base/conflict/.env"
test "$(sudo docker ps -q --filter label=com.docker.compose.project=bluegreen-edge | wc -l)" = 1
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy caddy validate --config /etc/caddy/Caddyfile
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy wget -qO- http://127.0.0.1:2019/config/ >/dev/null

# Verify actual key authentication and Docker access, not only file creation.
printf '127.0.0.1 %s\n' "$(sudo cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" > "$tmp/known_hosts"
ssh -i "$tmp/ci-key" -o UserKnownHostsFile="$tmp/known_hosts" -o StrictHostKeyChecking=yes \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    "$account@127.0.0.1" "$binary version --require-revision $revision && docker info >/dev/null"

# A different, correctly checksummed release is not an implicit upgrade.
mkdir "$tmp/other"
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.version=v0.0.1-ci -X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" \
    -o "$tmp/other/$asset" ./cmd/bluegreen)
(cd "$tmp/other" && sha256sum "$asset" > SHA256SUMS)
expect_error "A different Blue-Green binary is installed" install_release "$tmp/other" v0.0.1-ci --acme-email ci@example.invalid
test "$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")" = "$before"
echo "Full installer acceptance test passed on $(uname -m)"
 "$base/first/.env"
test "$(sudo sha256sum /etc/bluegreen/openbao-host/projects/{first,second}.json /etc/bluegreen/openbao/first/{role_id,secret_id,binding})" = "$enrollment_before"
expect_error "already configured differently" sudo "$binary" server configure --user "$account" --public-key-file "$tmp/ci-key.pub" --external-openbao https://bao.example.invalid --admin-token-file "$recovery"
before=$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")
sudo cmp "$base/edge/.env" "$base/second/.env"
test "$(sudo stat -c '%U:%a' "$base/second/.env")" = "$account:600"
sudo test ! -e "$base/first/bluegreen"
sudo test ! -e "$base/second/bluegreen"

# Public legacy provisioning operations are not accepted.
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server project --project conflict --http-port 19080
expect_error "unknown server command" sudo "$binary" server setup --user "$account"
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server edge
expect_error "unknown server command" sudo runuser -u "$account" -- "$binary" server authorize
expect_error "usage: bluegreen server openbao unseal" sudo runuser -u "$account" -- "$binary" server openbao ingress
# The writer role contains metadata only. Each SecretID is generated by OpenBao.
sudo jq -e '(.reader.secret_id | length > 0) and (.writer | has("secret_id") | not)' /etc/bluegreen/openbao-host/projects/first.json >/dev/null
sudo test ! -e "$base/conflict/.env"
test "$(sudo docker ps -q --filter label=com.docker.compose.project=bluegreen-edge | wc -l)" = 1
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy caddy validate --config /etc/caddy/Caddyfile
sudo docker compose --env-file "$base/edge/.env" -f "$base/edge/compose.yml" exec -T caddy wget -qO- http://127.0.0.1:2019/config/ >/dev/null

# Verify actual key authentication and Docker access, not only file creation.
printf '127.0.0.1 %s\n' "$(sudo cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" > "$tmp/known_hosts"
ssh -i "$tmp/ci-key" -o UserKnownHostsFile="$tmp/known_hosts" -o StrictHostKeyChecking=yes \
    -o BatchMode=yes -o IdentitiesOnly=yes -o ConnectTimeout=10 \
    "$account@127.0.0.1" "$binary version --require-revision $revision && docker info >/dev/null"

# A different, correctly checksummed release is not an implicit upgrade.
mkdir "$tmp/other"
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.version=v0.0.1-ci -X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" \
    -o "$tmp/other/$asset" ./cmd/bluegreen)
(cd "$tmp/other" && sha256sum "$asset" > SHA256SUMS)
expect_error "A different Blue-Green binary is installed" install_release "$tmp/other" v0.0.1-ci --acme-email ci@example.invalid
test "$(sudo sha256sum "$binary" "$base/first/.env" "$home/.ssh/authorized_keys")" = "$before"
echo "Full installer acceptance test passed on $(uname -m)"
