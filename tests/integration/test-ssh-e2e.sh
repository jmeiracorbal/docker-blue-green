#!/usr/bin/env bash
set -euo pipefail

# End-to-end SSH and Docker test on a disposable GitHub-hosted Linux runner.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
FIXTURE="$ROOT/tests/fixtures/remote-e2e"
TMP="$(mktemp -d)"
SSH_PORT=22222
REGISTRY_PORT=5005
REGISTRY_CONTAINER="bluegreen-e2e-registry-$$"
SSH_USER="$(id -un)"
SSH_TARGET="$SSH_USER@127.0.0.1"
REMOTE_REL=".local/share/docker-blue-green/bge2e"
REMOTE_DIR="$HOME/$REMOTE_REL"
APP_REPO="localhost:$REGISTRY_PORT/bge2e-app"
INFRA_REPO="localhost:$REGISTRY_PORT/bge2e-file-reader"
TASK_REPO="localhost:$REGISTRY_PORT/bge2e-file-check"
ENGINE=/usr/local/bin/bluegreen
[[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_ENVIRONMENT:-}" == github-hosted ]] || {
  echo "This test requires a disposable GitHub-hosted runner" >&2
  exit 1
}
[[ ! -e "$ENGINE" && ! -L "$ENGINE" ]] || {
  echo "Refusing to overwrite an installed engine" >&2
  exit 1
}

cleanup() {
  local status=$?
  trap - EXIT
  set +e
  if [[ -f "$REMOTE_DIR/.env" ]]; then
    for slot in blue green infrastructure; do
      mapfile -t ids < <(docker ps -aq --filter "label=com.docker.compose.project=bge2e-$slot")
      if ((${#ids[@]})); then docker rm -f "${ids[@]}" >/dev/null 2>&1; fi
    done
    if [[ -f "$HOME/.local/share/docker-blue-green/edge/.env" ]]; then
      (cd "$HOME/.local/share/docker-blue-green/edge" && docker compose --env-file .env \
        -f compose.yml down --volumes --remove-orphans) >/dev/null 2>&1
      rm -rf "$HOME/.local/share/docker-blue-green/edge"
    fi
  fi
  docker volume rm bluegreen-host-scope >/dev/null 2>&1
  docker rm -f "$REGISTRY_CONTAINER" >/dev/null 2>&1
  if [[ -f "$TMP/sshd.pid" ]]; then
    sudo kill "$(cat "$TMP/sshd.pid")" >/dev/null 2>&1
  fi
  sudo rm -f "$ENGINE"
  rm -rf "$REMOTE_DIR" "$TMP"
  exit "$status"
}
trap cleanup EXIT

# This disposable runner already has home directories created by the runner
# image. Prepare their permissions before invoking native server provisioning;
# never relax the production directory checks.
for path in "$HOME" "$HOME/.local" "$HOME/.local/share" "$HOME/.local/share/docker-blue-green"; do
  [[ ! -L "$path" ]] || { echo "Unexpected symlink in fixture path: $path" >&2; exit 1; }
  if [[ ! -e "$path" ]]; then install -d -m 700 "$path"; fi
  [[ -d "$path" && -O "$path" ]] || { echo "Unexpected fixture directory owner: $path" >&2; exit 1; }
  chmod go-w "$path"
done

ssh-keygen -q -t ed25519 -N "" -f "$TMP/client"
ssh-keygen -q -t ed25519 -N "" -f "$TMP/host"
cp "$TMP/client.pub" "$TMP/authorized_keys"
chmod 600 "$TMP/authorized_keys"
printf '[127.0.0.1]:%s %s\n' "$SSH_PORT" "$(cut -d' ' -f1,2 "$TMP/host.pub")" > "$TMP/known_hosts"

cat > "$TMP/sshd_config" <<EOF
Port $SSH_PORT
ListenAddress 127.0.0.1
HostKey $TMP/host
PidFile $TMP/sshd.pid
AuthorizedKeysFile $TMP/authorized_keys
StrictModes no
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
UsePAM yes
AllowUsers $SSH_USER
Subsystem sftp /usr/lib/openssh/sftp-server
LogLevel VERBOSE
EOF
sudo install -d -m 755 /run/sshd
sudo /usr/sbin/sshd -t -f "$TMP/sshd_config"
sudo /usr/sbin/sshd -f "$TMP/sshd_config" -E "$TMP/sshd.log"

SSH_ARGS=(-i "$TMP/client" -p "$SSH_PORT" -o "UserKnownHostsFile=$TMP/known_hosts" -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=3)
SCP_ARGS=(-i "$TMP/client" -P "$SSH_PORT" -o "UserKnownHostsFile=$TMP/known_hosts" -o StrictHostKeyChecking=yes -o BatchMode=yes)
for _ in {1..15}; do
  if ssh "${SSH_ARGS[@]}" "$SSH_TARGET" true 2>/dev/null; then break; fi
  sleep 1
done
if ! ssh "${SSH_ARGS[@]}" "$SSH_TARGET" 'docker info >/dev/null'; then
  echo "SSH authentication failed; server diagnostics:" >&2
  sudo tail -n 50 "$TMP/sshd.log" >&2 || true
  exit 1
fi

docker run -d --rm --name "$REGISTRY_CONTAINER" \
  -p "127.0.0.1:$REGISTRY_PORT:5000" registry:2 >/dev/null
for _ in {1..20}; do
  if curl -fsS "http://127.0.0.1:$REGISTRY_PORT/v2/" >/dev/null; then break; fi
  sleep 1
done
curl -fsS "http://127.0.0.1:$REGISTRY_PORT/v2/" >/dev/null

cp -a "$FIXTURE/app" "$TMP/app"
build_release() {
  local version="$1"
  printf '%s\n' "$version" > "$TMP/app/version.txt"
  docker build --quiet -t "$APP_REPO:$version" "$TMP/app" >/dev/null
  docker push "$APP_REPO:$version" >/dev/null
  local digest
  digest="$(docker image inspect --format '{{index .RepoDigests 0}}' "$APP_REPO:$version")"
  [[ "$digest" =~ @sha256:[a-f0-9]{64}$ ]] || { echo "Missing OCI digest: $digest" >&2; exit 1; }
  printf '%s\n' "$digest"
}

# Infrastructure services built from the repository are released as images too.
build_infrastructure_image() {
  local repository="$1"
  docker build --quiet -t "$repository:v1" "$FIXTURE/deploy/infrastructure" >/dev/null
  docker push "$repository:v1" >/dev/null
  local digest
  digest="$(docker image inspect --format '{{index .RepoDigests 0}}' "$repository:v1")"
  [[ "$digest" =~ @sha256:[a-f0-9]{64}$ ]] || { echo "Missing OCI digest: $digest" >&2; exit 1; }
  printf '%s\n' "$digest"
}

echo "Building and publishing immutable fixture releases..."
FILE_READER_IMAGE="$(build_infrastructure_image "$INFRA_REPO")"
FILE_CHECK_IMAGE="$(build_infrastructure_image "$TASK_REPO")"
V1_IMAGE="$(build_release v1)"
V2_IMAGE="$(build_release v2)"
V3_IMAGE="$(build_release v3)"
# The publisher and deployment host share this disposable Docker daemon.
# Remove the publisher's local tags so deployment acquires images from the
# registry, and retention measures deployed references, not build artifacts.
docker image rm "$APP_REPO:v1" "$APP_REPO:v2" "$APP_REPO:v3" "$INFRA_REPO:v1" "$TASK_REPO:v1" >/dev/null

revision=$(git -C "$ROOT" rev-parse HEAD)
(cd "$ROOT" && CGO_ENABLED=0 go build -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" -o "$TMP/bluegreen" ./cmd/bluegreen)
sudo install -m 755 "$TMP/bluegreen" "$ENGINE"
identity=$(ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "$ENGINE version --require-revision '$revision'")
[[ "$identity" == "bluegreen development ($revision)" ]]
# Reject mismatched revisions before transferring a deployment bundle.
if ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "$ENGINE version --require-revision 0000000000000000000000000000000000000000"; then
  echo "Mismatched installed revision was accepted" >&2
  exit 1
fi
ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "install -d -m 700 '$REMOTE_REL/.incoming'"
# A registered project's environment names its private ingress network.
sed 's/^DEPLOY_NETWORK=\(.*\)$/DEPLOY_NETWORK=\1-ingress-bge2e/' "$FIXTURE/.env.example" > "$TMP/project.env"
chmod 600 "$TMP/project.env"
scp "${SCP_ARGS[@]}" "$TMP/project.env" "$SSH_TARGET:$REMOTE_REL/.env"
# Provision through the same native server worker as a real installation.
ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "$ENGINE --internal-server-worker edge e2e@example.invalid 127.0.0.1:18080 127.0.0.1:18443"
deploy_release() {
  local version="$1" image="$2" external_tag bundle_id source_dir
  # Each release carries a different external infrastructure declaration.
  # The engine must resolve it, pull by digest and retain it with the slot.
  case "$version" in
    v1) external_tag=1.36.1 ;;
    v2) external_tag=1.37.0 ;;
    v3) external_tag=1.36.0 ;;
    *) echo "Unexpected fixture release: $version" >&2; return 1 ;;
  esac
  source_dir="$TMP/bundle-$version"
  if [[ ! -d "$source_dir" ]]; then
    cp -a "$FIXTURE" "$source_dir"
    sed -i "s|image: busybox:1.36.1|image: busybox:$external_tag|" "$source_dir/deploy/infrastructure/compose.yml"
  fi
  bundle_id=$("$TMP/bluegreen" bundle pack --dir "$source_dir" --output "$TMP/deploy-$version.tgz")
  [[ "$bundle_id" =~ ^[0-9a-f]{64}$ ]] || return 1
  scp "${SCP_ARGS[@]}" "$TMP/deploy-$version.tgz" "$SSH_TARGET:$REMOTE_REL/.incoming/deploy.tgz"
  jq -n --arg version "$version" --arg image "$image" --arg reader "$FILE_READER_IMAGE" --arg task "$FILE_CHECK_IMAGE" \
    '{project:"bge2e", version:$version, images:{app:$image, "file-reader":$reader, "file-check":$task}, routes:[{host:"e2e.localhost",service:"app",port:8080}]}' \
    > "$TMP/release.json"
  scp "${SCP_ARGS[@]}" "$TMP/release.json" "$SSH_TARGET:$REMOTE_REL/.incoming/release.json"
  ssh "${SSH_ARGS[@]}" "$SSH_TARGET" \
    "cd '$REMOTE_REL' && umask 077 && $ENGINE deploy --dir . --release .incoming/release.json --env-file .env --bundle-archive .incoming/deploy.tgz --bundle-digest '$bundle_id'"
}

assert_route() {
  local expected_version="$1" expected_slot="$2" response actual
  for _ in {1..45}; do
    if response="$(curl -ksSf --max-time 3 \
       --resolve e2e.localhost:18443:127.0.0.1 \
       https://e2e.localhost:18443/version 2>/dev/null)"; then
      actual="$(jq -r '.version + " " + .slot' <<< "$response")"
      if [[ "$actual" == "$expected_version $expected_slot" ]]; then
        echo "Verified active route: $actual"
        return 0
      fi
    fi
    sleep 1
  done
  echo "Unexpected active route: ${response:-no response}; expected $expected_version $expected_slot" >&2
  return 1
}

set_failure() {
  local name="$1" value="$2"
  [[ "$name" == E2E_FAIL_BEFORE_START || "$name" == E2E_FAIL_BEFORE_SWITCH ]] || exit 1
  [[ "$value" == 0 || "$value" == 1 ]] || exit 1
  ssh "${SSH_ARGS[@]}" "$SSH_TARGET" \
    "sed -i 's/^$name=.*/$name=$value/' '$REMOTE_REL/.env'"
}

expect_failed_hook() {
  local stage="$1" version="$2" image="$3" output
  if output="$(deploy_release "$version" "$image" 2>&1)"; then
    echo "Deployment $version unexpectedly passed $stage" >&2
    return 1
  fi
  if ! grep -q "lifecycle $stage" <<< "$output"; then
    echo "Deployment failed for an unexpected reason: $output" >&2
    return 1
  fi
  echo "Verified $stage failure without a traffic switch"
}

echo "Verifying SSH deployment, failed hooks, recovery and rollback..."
deploy_release v1 "$V1_IMAGE"
assert_route v1 blue
# A persistent built service with a hook must remain running. A declared
# one-off service must not leave a persistent or exited task container.
reader_id="$(docker ps -q --filter label=com.docker.compose.project=bge2e-infrastructure --filter label=com.docker.compose.service=file-reader)"
test -n "$reader_id"
test "$(docker inspect --format '{{.Image}}' "$reader_id")" = "$(docker image inspect --format '{{.Id}}' "$FILE_READER_IMAGE")"
test "$(docker inspect --format '{{.State.Running}}' "$reader_id")" = true
test -z "$(docker ps -aq --filter label=com.docker.compose.project=bge2e-infrastructure --filter label=com.docker.compose.service=file-check)"
# The external OCI digest is part of the same committed generation.
external_reference() {
  ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "cat '$REMOTE_REL/.bluegreen/state.json'" | jq -er '.active_external_images["external-cache"]'
}
external_v1="$(external_reference)"
[[ "$external_v1" =~ ^docker\.io/library/busybox@sha256:[a-f0-9]{64}$ ]]
external_id="$(docker ps -q --filter label=com.docker.compose.project=bge2e-infrastructure --filter label=com.docker.compose.service=external-cache)"
test -n "$external_id"
test "$(docker inspect --format '{{.Image}}' "$external_id")" = "$(docker image inspect --format '{{.Id}}' "$external_v1")"
bundle_id=$(ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "cat '$REMOTE_REL/.bluegreen/state.json'" | jq -er .active_bundle)
[[ "$bundle_id" =~ ^[a-f0-9]{64}$ ]]
ssh "${SSH_ARGS[@]}" "$SSH_TARGET" \
  "cd '$REMOTE_REL' && test ! -e deploy && test \$(stat -c %a .bluegreen/bundles/$bundle_id/deploy/bundle-readable.txt) = 644 && test \$(stat -c %a .bluegreen/bundles/$bundle_id/deploy/infrastructure/copy-readable.txt) = 644"

set_failure E2E_FAIL_BEFORE_START 1
expect_failed_hook before_start v2 "$V2_IMAGE"
assert_route v1 blue
set_failure E2E_FAIL_BEFORE_START 0
deploy_release v2 "$V2_IMAGE"
assert_route v2 green
external_v2="$(external_reference)"
[[ "$external_v2" != "$external_v1" ]]
docker image inspect "$external_v1" "$external_v2" >/dev/null

set_failure E2E_FAIL_BEFORE_SWITCH 1
expect_failed_hook before_switch v3 "$V3_IMAGE"
assert_route v2 green
set_failure E2E_FAIL_BEFORE_SWITCH 0
deploy_release v3 "$V3_IMAGE"
assert_route v3 blue
# Default retention protects exactly blue and green, not the evicted v1.
if docker image inspect "$V1_IMAGE" >/dev/null 2>&1; then
  echo "Evicted v1 digest remains after committed cleanup" >&2
  exit 1
fi
external_v3="$(external_reference)"
[[ "$external_v3" != "$external_v1" && "$external_v3" != "$external_v2" ]]
if docker image inspect "$external_v1" >/dev/null 2>&1; then
  echo "Evicted external infrastructure digest remains after committed cleanup" >&2
  exit 1
fi
docker image inspect "$V2_IMAGE" "$V3_IMAGE" "$external_v2" "$external_v3" >/dev/null
ssh "${SSH_ARGS[@]}" "$SSH_TARGET" "test ! -e '$REMOTE_REL/.bluegreen/infrastructure-images.json'"

ssh "${SSH_ARGS[@]}" "$SSH_TARGET" \
  "cd '$REMOTE_REL' && $ENGINE rollback --dir . --project bge2e --env-file .env"
assert_route v2 green

echo "SSH end-to-end fixture passed."
