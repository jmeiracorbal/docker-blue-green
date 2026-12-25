# Installation and release binaries

[Main README](../README.md) · [Getting started](getting-started.md)

## Requirements

- Bash and curl for the installer; jq for client canary selection. Go 1.23 or later only to build from source.
- Git for versioning application changes, and Docker Compose v2 to import an existing Compose project. The client installer does not install these tools.
- The server installer provisions managed OpenBao by default, or enrolls an explicitly selected external HTTPS instance. No local OpenBao CLI is required.

## Supported platforms

Blue-Green targets Unix and Unix-like development environments, with a Linux-only deployment server. The server contract is distribution-independent:

- Linux on AMD64 (x86-64) or ARM64 (AArch64).
- Docker Engine using the local system Docker socket.
- Docker Compose v2.
- systemd as the service manager.

OpenSSH is required for remote deployment. The installer provisions these dependencies on supported distributions, while the Go engine owns the common deployment and project configuration. Distribution-specific bootstrap code must remain separate from deployment logic; unsupported systems are rejected explicitly.

| Platform | Server installer status |
| --- | --- |
| Ubuntu 24.04 LTS | Implemented; native AMD64 and ARM64 acceptance matrix |
| Ubuntu 26.04 LTS | Implemented; full installer acceptance coverage pending |
| Ubuntu 22.04 LTS | Implemented; full installer acceptance coverage pending |
| Debian 12 and 13 | Implemented; full installer acceptance coverage pending |
| Fedora, Rocky Linux, AlmaLinux and RHEL | Planned; not supported by the current installer |
| openSUSE and Arch Linux | Planned; not supported by the current installer |
| Alpine Linux with OpenRC | Outside the current systemd-based server contract |
| macOS (Intel and Apple Silicon) | Client only |
| Windows via WSL (Linux AMD64/ARM64) | Client only; no native Windows installer |
| FreeBSD | Not supported |

The matrix distinguishes server bootstrap coverage from client installation. The same release distributes Linux and macOS binaries for AMD64 and ARM64. Linux client installation does not require systemd or a supported server distribution. Windows users run the Linux client installer inside WSL as a regular Linux user. macOS and WSL are not deployment servers.

## Installation

The single installer requires exactly one explicit mode: `--client` or `--server`. Both accept `--canary` or `--version TAG`; the default channel is stable. Select the same published engine revision on the client and server. Older releases may not contain macOS assets.

### Client installer

On Linux, macOS or inside WSL, run as your normal user (no sudo):

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | bash -s -- --client
```

Append `--canary` for prereleases (requires jq), or `--version TAG` for an exact release. The installer installs the verified native executable at `$HOME/.local/bin/bluegreen`. Ensure `$HOME/.local/bin` is on your shell PATH. It does not configure Docker, SSH, Caddy, server credentials or repository files. No Go compiler is needed. Git and Docker Compose v2 are prerequisites for repository integration; install them separately before working with an existing Compose project.

From the application repository, run `bluegreen init`, `bluegreen configure` and `bluegreen config check`, then review and commit/push the generated files using Git. Neither the installer nor the CLI automatically pushes or changes server infrastructure in client installation.

### Linux server installer

On Debian 12/13 or Ubuntu 22.04/24.04/26.04 LTS with systemd, AMD64 or ARM64, run the installer directly. Review the [installer source](../installer.sh) before executing downloaded code with administrative privileges.

Latest stable release (default):

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server
```

Latest published prerelease (canary channel; includes alpha, beta and release candidates):

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server --canary
```

Exact release, for example:

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server --version v0.1.0-beta.5
```

`--canary` and `--version` are mutually exclusive. Canary selection uses GitHub's published prerelease metadata, ordered by publication time, ignoring drafts. If jq is missing, the installer provisions it from APT before querying release metadata. Neither channel falls back to another channel or an older release. An unavailable release or missing verified assets fails explicitly. The exact tag must contain assets for the selected platform; an older beta may contain Linux assets only.

The installer verifies the selected architecture's binary against its SHA-256 manifest and checks the embedded release identity. Interactive prompts use the controlling terminal, not the script stream. Transfer only the CI Ed25519 public key to the server. All prompts can be supplied explicitly for unattended installation (create the root-owned recovery directory with mode 0700 first):

```bash
sudo install -d -m 700 /root/bluegreen-recovery
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/v0.1.0-beta.5/installer.sh | sudo bash -s -- \
  --server --version v0.1.0-beta.5 --user deploy \
  --public-key-file ci-key.pub --acme-email admin@example.com \
  --openbao-domain bao1.example.net --recovery-file /root/bluegreen-recovery/recovery.json
```

The Edge publishes ports 80 and 443, which browsers and certificate validation expect, so keep them on a real server. `--http-port` and `--https-port` set other host ports for isolated environments such as disposable test machines. They apply when the server is first configured; changing them afterwards requires an explicit migration.

The stable and canary channels select the target version; they do not automatically replace a different installed engine. Published releases must contain the installer-compatible binary assets and `SHA256SUMS`.

For a new host, the installer provisions Docker Engine, Compose and OpenSSH, then delegates host configuration to the Go CLI. Existing operational installations are preserved. Incomplete or conflicting installations and upgrades require explicit administration. The installer rejects a different installed binary before changing host packages or project settings. Native acceptance tests cover Ubuntu 24.04 AMD64 and ARM64.

Docker group membership is effectively root access. Use a single dedicated deployment account per host. Configure application-specific values, DNS and the GitHub secrets separately. The installer does not perform an application deployment.

The server installer selects managed OpenBao by default, or an external HTTPS origin. Managed mode uses `--openbao-domain bao.example.com`, persistent single-node Raft storage, a loopback-only administration listener and the existing shared Edge for authenticated HTTPS imports. External mode uses `--external-openbao https://bao.example.com`. The installer provisions the shared backend without registering a project. A subsequent `sudo bluegreen server invite miapi` enrolls the project and generates a one-use connection code. Managed initialization requires administrator-controlled recovery material (`--recovery-file FILE`); an initialized instance may use `--admin-token-file FILE`. External enrollment requires the latter. The administrator retains recovery material offline and explicitly unseals after a restart. DNS and certificate issuance remain prerequisites. See the [onboarding guide](getting-started.md) and [secrets lifecycle](secrets.md).

### Release binaries

The distribution workflow builds four binaries and publishes them after integrity checks and native client acceptance on Linux AMD64/ARM64 and macOS Intel/Apple Silicon:

| Asset | Purpose |
| --- | --- |
| `bluegreen-linux-amd64` | Linux x86-64 binary |
| `bluegreen-linux-arm64` | Linux AArch64 binary |
| `bluegreen-darwin-amd64` | macOS Intel binary |
| `bluegreen-darwin-arm64` | macOS Apple Silicon binary |
| `SHA256SUMS` | SHA-256 checksums of all four binaries |

Release tags follow `vMAJOR.MINOR.PATCH`, with an optional prerelease suffix. Assets are built from the tagged commit, with CGO disabled. `bluegreen version` identifies the release tag and full source commit embedded in the binary. The publication workflow does not overwrite existing assets.

Download the binary for the target architecture and the checksum manifest from the same trusted release. Verify the selected binary before executing it. For example, on an AMD64 host, in a directory containing those two files:

```bash
grep -E '^[0-9a-f]{64}  bluegreen-linux-amd64$' SHA256SUMS | sha256sum --check --strict
```

A SHA-256 checksum detects corruption or unexpected content; the manifest must itself come from a trusted source. It is not a publisher signature. Assets are available only after the release distribution workflow completes successfully. The installer automates this download and verification.

## Build from source

From a clean checkout of the exact engine release commit:

```bash
revision=$(git rev-parse --verify HEAD)
test -z "$(git status --porcelain)"
go build -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" -o bluegreen ./cmd/bluegreen
```

The full revision is mandatory for `init` and `configure`. Unstamped builds may execute local engine commands, but cannot generate or reconcile deployable workflows. Install the same engine revision on the deployment host before enabling new workflows. `bluegreen configure` reconciles all managed workflow pins with the executable's revision, whether or not custom CI runners are configured. The installer selects a release once and does not silently replace another installed revision.
