# Docker blue-green

[![Test CLI](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-cli.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-cli.yml) [![Deployment engine](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-engine.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-engine.yml) [![Compose validation](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/validate.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/validate.yml) [![OpenBao integration](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-openbao.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-openbao.yml)

**Documentation:** [Getting started](docs/getting-started.md) · [Deployment lifecycle (English)](docs/README.md) · [Deployment lifecycle (Spanish)](docs/README.es.md) · [Secrets lifecycle (English)](docs/secrets.md) · [Secrets lifecycle (Spanish)](docs/secrets.es.md) · [Shared Edge](docs/edge.md)

A reusable, framework-independent foundation for Blue-Green deployments using Docker Compose and Caddy.

## Documentation

Start with the [Getting started guide](docs/getting-started.md), which walks through an existing API and PostgreSQL project, interactive setup, server and GitHub prerequisites, the first two releases, rollback and transaction recovery. It identifies exactly which steps the user performs and which the engine automates.

The complete path from an existing Compose project to a guarded pull request, OCI release, optional SSH deployment, shared Edge routing and rollback is documented in [English](docs/README.md) and [Spanish](docs/README.es.md). Both guides distinguish checks that run in GitHub Actions from production-host operations. The optional OpenBao and GitHub repository secrets lifecycle is documented separately in [English](docs/secrets.md) and [Spanish](docs/secrets.es.md).

## Repository structure

- `cmd/`: CLI entry point.
- `internal/`: Go engine packages and their package-level tests.
- `templates/`: declarative resources for Edge, project scaffolding, consumer workflows and OpenBao/systemd. The `embed.go` package compiles them into the executable; no external template directory is required at runtime.
- `tests/fixtures/`: isolated consumer applications used by integration tests.
- `tests/integration/`: shell-based installation, SSH and release-selection tests.
- `scripts/`: release build tooling.
- `docs/`: user and architecture documentation.
- `.github/workflows/`: executable CI and reusable workflows.

The repository is the engine, not a consumer deployment. Application `deploy/` and `.env.example` files are generated in the consumer repository by `bluegreen init`; the engine's own CI validates those generated files.

## Features

- Initialize an existing Docker Compose project without rewriting its source files.
- Separate application services from long-lived infrastructure.
- Prepare isolated Blue/Green application project names and a shared Docker network.
- Preserve service configuration, named volumes and relative paths where safe.
- Generate `.env.example` with empty values, and avoid overwriting customized deployment files.
- Install the release workflow and a mandatory Blue-Green validation workflow, both pinned to immutable engine commits.
- Configure GitHub Actions runners once in `deploy/bluegreen.yml` (`ci.runner_labels`); initialization and configuration keep generated callers in sync without application-specific workflows.

Blue-Green deployment and rollback are available through the CLI. Production integration requires a configured Docker host, route definitions, registry access and compatible application healthchecks.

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

On Debian 12/13 or Ubuntu 22.04/24.04 LTS with systemd, AMD64 or ARM64, run the installer directly. Review the [installer source](installer.sh) before executing downloaded code with administrative privileges.

Latest stable release (default):

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server
```

Latest published prerelease (canary channel; includes alpha, beta and release candidates):

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server --canary
```

Exact release, for example the illustrative beta tag:

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server --version v0.1.0-beta.1
```

`--canary` and `--version` are mutually exclusive. Canary selection uses GitHub's published prerelease metadata, ordered by publication time, ignoring drafts. If jq is missing, the installer provisions it from APT before querying release metadata. Neither channel falls back to another channel or an older release. An unavailable release or missing verified assets fails explicitly. The exact tag must contain assets for the selected platform; an older beta may contain Linux assets only.

The installer verifies the selected architecture's binary against its SHA-256 manifest and checks the embedded release identity. Interactive prompts use the controlling terminal, not the script stream. Transfer only the CI Ed25519 public key to the server. All prompts can be supplied explicitly for unattended installation:

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- \
  --server --canary --user deploy --project miapi \
  --public-key-file ci-key.pub --acme-email admin@example.com
```

The stable and canary channels select the target version; they do not automatically replace a different installed engine. Published releases must contain the installer-compatible binary assets and `SHA256SUMS`.

For a new host, the installer configures Docker's signed APT repository, installs Docker Engine, Compose and OpenSSH, and delegates account and project provisioning to the Go CLI. Existing operational Docker and SSH installations are preserved. Incomplete or conflicting runtime installations require explicit administration; packages, data, existing binary versions, SSH policies and project environments are not silently replaced. Repeating installation with the same release and settings is supported. A different installed binary requires an explicit upgrade procedure; the installer rejects it before changing host packages or project settings. The acceptance job exercises the real APT bootstrap on disposable Ubuntu 24.04 AMD64 and ARM64 runners after removing their preinstalled runtime, retries a partially provisioned host, authenticates over SSH and verifies repeated installation. The job supplies locally built release assets instead of publishing test releases. Debian and Ubuntu 22.04 support is not covered by this acceptance matrix.

Docker group membership is effectively root access. Use a single dedicated deployment account per host. Configure application-specific values, DNS and the GitHub secrets separately. The installer does not perform an application deployment.

The server installer selects managed OpenBao by default, or an external HTTPS origin. Managed mode uses `--openbao-domain bao.example.com`, persistent single-node Raft storage, a loopback-only administration listener and the existing shared Edge for authenticated HTTPS imports. External mode uses `--external-openbao https://bao.example.com`. The installer provisions project-scoped reader/writer identities, the proxy and reconciliation timer, and creates a protected writer credential for the developer. Managed initialization requires administrator-controlled recovery material (`--recovery-file FILE`); an initialized instance may use `--admin-token-file FILE`. External enrollment requires the latter. The administrator retains recovery material offline and explicitly unseals after a restart. DNS and certificate issuance remain prerequisites. See the [onboarding guide](docs/getting-started.md) and [secrets lifecycle](docs/secrets.md).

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

### Prepare the deployment server

The Go CLI can prepare the deployment account and project environment on a Linux host with Docker Engine, Compose v2 and OpenSSH already installed. The installer automates the operating-system bootstrap.

Create a dedicated Ed25519 SSH key pair on a trusted administration machine. Transfer **only the public key** to the server. Keep the private key for the application's `SERVER_SSH_PRIVATE_KEY` repository secret.

Run the account provisioning command with administrative privileges, using an installed CLI accessible to the deployment account:

```bash
sudo bluegreen server setup --user deploy --public-key-file /path/to/ci-key.pub
```

The command creates a missing account, adds it to the Docker group and installs the public key without replacing existing authorized keys or changing their restrictions. Docker group membership grants effective root privileges. Select a dedicated, trusted account; do not use a system account. The command does not change the SSH daemon's listening port, authentication policy or host keys.

Next, run the project preparation command as that account:

```bash
sudo runuser -u deploy -- bluegreen server project --project miapi --acme-email admin@example.com
```

The project identifier must match the application's declarative contract. This command prepares `~/.local/share/docker-blue-green/miapi/.env` and reconciles the shared Edge using the deployment engine's existing Edge manager. The first project establishes the host-wide network, Caddy image, ACME identity and ports. Subsequent projects reuse the shared settings automatically:

```bash
sudo runuser -u deploy -- bluegreen server project --project anotherapi
```

Use the same deployment account for every project on the host. Existing project environments are preserved, including application-specific values. Conflicting shared settings, unsafe paths and non-local Docker contexts are rejected. The command is repeatable and does not deploy application containers or change existing routes. Configure any application-specific environment values, DNS and GitHub credentials separately.

### Build from source

From a clean checkout of the exact engine release commit:

```bash
revision=$(git rev-parse --verify HEAD)
test -z "$(git status --porcelain)"
go build -ldflags "-X github.com/jmeiracorbal/docker-blue-green/internal/buildinfo.revision=$revision" -o bluegreen ./cmd/bluegreen
```

The full revision is mandatory for `init` and `configure`. Unstamped builds may execute local engine commands, but cannot generate or reconcile deployable workflows. Install the same engine revision on the deployment host before enabling new workflows. `bluegreen configure` reconciles all managed workflow pins with the executable's revision, whether or not custom CI runners are configured. The installer selects a release once and does not silently replace another installed revision.

## Usage

Run inside an existing project:

```bash
bluegreen init
```

The CLI discovers `compose.yaml`, `compose.yml`, `docker-compose.yaml` or `docker-compose.yml` and asks whether each service is part of the application or shared infrastructure. For unattended setup, specify the classification explicitly:

```bash
bluegreen init --dir /path/to/project --app api,frontend --infrastructure postgres,redis
```

Select another input with `--compose path/to/file.yml`. If no Compose file exists, `init` creates a minimal application configuration that can be customized.

The generated files are:

```text
deploy/
├── compose.yml
├── bluegreen.yml
└── infrastructure/
    └── compose.yml  # only when stateful services are present
.github/workflows/release.yml
.github/workflows/blue-green.yml
.github/blue-green.env
.env.example
```

The engine itself owns the shared Edge directory and Caddy templates; **application scaffolds do not include a Caddy container**.

Configure the single project-level contract after initialization:

```bash
bluegreen configure
bluegreen config check
```

The guided CLI configures the project identifier, application hostname, container port, OCI registry and optional SSH deployment. Automation can pass the same non-secret values without prompts:

```bash
bluegreen configure --project myapp --host api.example.com --service api --port 8000 \
  --registry-host ghcr.io --registry-repository company/myapp --registry-username publisher
```

The project identity, registry, lifecycle, deployment target, and OpenBao
references belong to `deploy/bluegreen.yml`:

```yaml
version: 1
project: myapp
registry:
  host: ghcr.io
  repository: company/myapp
  username: publisher
```

Public routes are declared only in `deploy/compose.yml`, under the Compose
extension `x-bluegreen.ingress`. The interactive `bluegreen configure` command
updates this extension; it does not duplicate routes into `bluegreen.yml`:

```yaml
services:
  api:
    image: "${API_IMAGE}"
    expose:
      - "8000"
    networks:
      bluegreen:
        aliases: ["${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api"]

networks:
  bluegreen:
    external: true
    name: "${DEPLOY_NETWORK}"

x-bluegreen:
  ingress:
    - host: api.example.com
      service: api
      port: 8000
```

The engine validates every ingress target against a versioned application
service, then produces `<project>.caddy` within the host-wide Edge installation.
It rejects the old `routes:` field in `deploy/bluegreen.yml` rather than
silently retaining two routing authorities.

To enable remote deployment, add the verified SSH target to the same configuration with `bluegreen configure --deploy-host ... --deploy-user ... --deploy-port ... --deploy-known-hosts ...`. Its `deployment` block is absent (and deployment disabled) until configured. The `known_hosts` value is the verified **public** SSH host key; never store the private SSH key here.

The file also contains optional OpenBao KV references. Legacy `deploy/routes.json` and `deploy/secrets.json` are rejected rather than silently ignored: move their settings into the project contract before deploying. Docker Compose retains service definitions, persistent volumes and networking. The immutable release JSON remains a runtime input (image digests and version), and the engine rejects a release whose project or routes differ from the Compose ingress and project contract. `bluegreen config export` validates the OCI registry configuration and emits project, routes, registry and optional deployment settings as JSON for the reusable workflows. It never includes OpenBao references, tokens or SSH private keys.

Set the environment variables required by the generated Compose files and the shared Edge installation. Edge is a single host-wide Caddy managed by bluegreen under the sibling `edge/` directory of the project deployment roots; each project owns exactly one `apps/<project>.caddy` route file. Shared Caddy and its network are provisioned/reconciled once, never created in an application's infrastructure Compose. All applications on a server must use identical Edge configuration (`DEPLOY_NETWORK`, `CADDY_IMAGE`, `CADDY_ACME_EMAIL`, `HTTP_PORT`, `HTTPS_PORT`); a mismatch fails explicitly. See [Edge](docs/edge.md).

Set the environment variables required by the generated Compose files. Application images use per-service variables such as `API_IMAGE` so that releases can provide immutable image references. Host-published application ports are converted into container-only exposed ports; shared infrastructure remains outside the Blue/Green slots.

The initializer does not start containers. It rejects configurations that cannot be separated safely, and does not overwrite customized deployment files.


### Persistent service ingress

A persistent infrastructure service such as an S3-compatible object store may
explicitly opt into shared Edge ingress with `shared: true` in the application's
`x-bluegreen.ingress` contract. The engine routes it to
`<project>-infrastructure-<service>` on the shared Edge Docker network; unlike
application routes, its destination does not change between Blue and Green.
Only the explicitly declared infrastructure service must join the Edge network
with that alias. Keep databases, queues and private services on internal networks
unless there is a deliberate, justified ingress declaration. This does not
publish ports on the host or create per-application Caddy instances.

## Publishing images

A published GitHub Release builds every application service with a `build` definition in `deploy/compose.yml`. The images are pushed to the configured OCI registry with the release tag. Each resulting image digest is uploaded as a workflow artifact for later deployment.

Set the OCI destination and publishing username through `bluegreen configure`. The values are stored only in `deploy/bluegreen.yml`, shared with the deployment workflow. For GHCR publication, the generated release workflow passes GitHub's automatically provided `GITHUB_TOKEN` to the reusable OCI publisher. The consumer does not create an `OCI_REGISTRY_TOKEN` repository secret.

For a Compose service named `backend` and a release tagged `v1.2.0`, `registry.host: ghcr.io` and `registry.repository: company/myapp` publish `ghcr.io/company/myapp-backend:v1.2.0`. Immutable image digests are recorded for deployment.

`ghcr.io` is an example, not a default; the CLI requires an explicitly configured OCI destination.

The generated workflow calls the shared publisher at a fixed commit for reproducibility. The generated release workflow runs the full `blue-green` validation gate before publishing. With remote deployment enabled, this gate also requires the three GitHub repository secrets listed below, even if only publishing is intended. When deployment is disabled, those credentials are not required.

## Deploying

Define the public hostnames, application service names and container ports using `bluegreen configure`, which writes the `x-bluegreen.ingress` section of `deploy/compose.yml`. Every application container must have a working Docker healthcheck. Keep stateful services in `deploy/infrastructure/compose.yml`; migrations must remain compatible with the previously running application during a cutover.

The CLI can deploy a release manifest on a Docker host:

```bash
bluegreen deploy --dir . --release release.json --env-file .env
bluegreen rollback --dir . --project myapp --env-file .env
bluegreen recover --dir . --project myapp --env-file .env
```

The reusable remote workflow transfers the deployment bundle and image-digest manifest. It requires the host-wide CLI at `/usr/local/bin/bluegreen` and checks that its embedded source revision exactly matches the immutable workflow revision before transferring anything. It reads the optional SSH target and verified public host key from `deploy/bluegreen.yml`. If no deployment target is configured, the deployment job is skipped after publishing.

The same GitHub Actions secret names are used in every consuming repository:

| Secret | Purpose |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | SSH private key, required by the generated gate when remote deployment is enabled. |
| `OCI_REGISTRY_PULL_USERNAME` | Registry reader identity, required by the generated gate when remote deployment is enabled. |
| `OCI_REGISTRY_PULL_TOKEN` | Registry read token, required by the generated gate when remote deployment is enabled. |

The generated gate currently requires all three when remote deployment is enabled, including for public images. The low-level transport can authenticate only when credentials are supplied, but CI intentionally enforces the current project contract. GitHub supplies `GITHUB_TOKEN` for publishing; that token is never forwarded to the server. There are no repository-specific GitHub Actions variables for the OCI destination, project name or deployment host.

The deployment server retains its own non-secret Compose `.env` file in the deployment working directory. GitHub Actions neither uploads nor overwrites it; `DEPLOY_ENV` is no longer a GitHub secret. Set network, Caddy and port variables in that server-side file. Declared application and shared-service dotenv values are resolved from OpenBao; keep only non-secret Compose settings in the server-local file.

The deployment derives the registry hostname and exact image references from the release manifest; it does not need a second set of registry destination variables. No cloud-provider-specific identifiers are required.

The remote workflow runs over verified SSH. Shared Edge and project infrastructure remain up while the inactive application slot is prepared, then the shared Caddy is reloaded only after the new containers pass their healthchecks. After a successful cutover the former active slot is preserved for rollback until it is reused. A durable transaction invalidates the old rollback record before inactive-slot mutation; interrupted operations restore the last committed traffic and prune abandoned application artifacts. Use `bluegreen recover` after an uncertain command result. See the [transaction recovery guide](docs/README.md#transaction-recovery). A full server-level end-to-end test must be performed before using the workflow for production traffic.

## Declarative deployment lifecycle

Every Compose project can declare one-off operations through `deploy/bluegreen.yml`.
The deployment engine executes commands using the **immutable image of the
declared application service**, without framework-specific integrations or
separate shell scripts on the deployment host.

```yaml
lifecycle:
  before_start:
    - service: app
      entrypoint: /app/migrate
      args: [--non-interactive]
      timeout_seconds: 300
  before_switch:
    - service: app
      entrypoint: /app/verify
      args: [--readiness]
      timeout_seconds: 60
```

The commands are examples: each consuming application supplies its own
executables inside its published OCI image. `service` must be declared in the
application Compose file and be present in the release's digest-pinned image
set. The CLI passes the configured executable and argument list directly
to Docker Compose, without invoking a shell on the deployment host.

Execution order:

1. Recover any interrupted transaction, validate the immutable contract, prepare the OpenBao snapshot, and durably register the new operation before inactive-slot mutation. Reconcile shared Edge and infrastructure.
2. Pull the immutable application images. For new application releases,
   run `before_start` steps sequentially, each in an ephemeral container
   belonging to the inactive slot's Compose project.
3. Start the inactive application slot and require its Docker healthchecks
   to succeed.
4. Run `before_switch` steps sequentially. Switch Caddy only when **all**
   operations and healthchecks have succeeded.
5. Confirm the new stable state and preserve the former active slot for explicit rollback until its reuse.

Each step requires a Compose service, executable and a timeout between 1 and
3600 seconds; `args` is an optional list of literal arguments. The engine
uses `docker compose run --rm --no-deps -T --pull never --entrypoint`.
It rejects unknown YAML fields, invalid services and malformed operations.

A nonzero exit code or timeout aborts the deployment without changing the
active Caddy route. On retry, the engine recovers the last committed state before proceeding. The overwritten previous slot is no longer available for rollback.
Operations can run **more than once after a failure or interruption**;
database migrations must be idempotent and backward compatible with the
previous application version. No automatic database rollback is attempted.
An application rollback only restores container and routing state, not
database schema or data. Design schema changes using expand/migrate/contract.

Automatic OpenBao secret reconciliation skips lifecycle operations: a
credential rotation must not accidentally rerun database migrations. A
change to lifecycle instructions for the same already-active application
release is rejected; publish a new version instead.

Database-specific validators (including `schema-guard`) are **not bundled**
or required by this change. They may be evaluated as separate optional
validation integrations later.

## OpenBao integration

The project contract contains the HTTPS address, KV mount and references, never the secret values. Before committing, declare the selected dotenv field names for each service. After merging and preparing the server, import the values directly over HTTPS from the local repository:

```bash
bluegreen configure --openbao-url https://bao.example.com --env-file .env --env-service api
# Commit, push, merge, configure the GitHub secrets and provision the server.
BAO_WRITER_FILE="$HOME/.config/bluegreen/miapi-writer.json" bluegreen secrets import --env-file .env
```

The installer-generated credential is provided securely by the administrator, outside Git. The import never modifies the repository. During deployment the project-local read-only proxy resolves the declared references. Dotenv references are delivered as container environment variables; explicit file references remain available at `/run/secrets/<name>`. Application rollback retains its previous secret snapshot. Shared infrastructure credentials require explicit deployment for changes and are not rolled back with the application. Privileged Docker access can inspect environment values, so restrict the deployment account. See [secrets lifecycle](docs/secrets.md) ([Spanish](docs/secrets.es.md)) for the complete contract and validation boundaries.

## Required Blue-Green validation

See the complete [integration and deployment lifecycle](docs/README.md) ([Spanish version](docs/README.es.md)) for the required GitHub ruleset, repository-secret checks, image publication and server transition.

`bluegreen init` generates `.github/workflows/blue-green.yml`. This workflow
runs on pull requests, pushes to main/master, and merge groups. It invokes a
revision-pinned, reusable validator and finishes with a dedicated job named
`blue-green`, which fails when the upstream validation fails or is skipped.

The reusable validation covers repository structure, the declared OpenBao and
GitHub secret **requirements** (via `bluegreen secrets plan`, without values
or access to secret stores), the public route/export contract, and the
Docker Compose manifests using `.github/blue-green.env`. The generated CI
environment contains only artificial, non-secret placeholders. CI does not
seed or read real OpenBao values.

To make the check truly **blocking for merges**, the repository owner must
make the exact `blue-green` job a required status check on the protected
branch or ruleset. Merely creating a GitHub Actions workflow cannot change
repository branch protection. Do not add path filters to the workflow.

The deployment secret readiness check is a separate trusted-server operation
(`bluegreen secrets check`) after OpenBao provisioning. It is not executed on
untrusted pull request code; secret values must never be copied into a PR,
CI fixtures, logs, or generated files.

### Checking configured GitHub repository secrets

The generated `repository-secrets` job runs in GitHub Actions, not on the Docker deployment host. GitHub evaluates only the presence of `SERVER_SSH_PRIVATE_KEY`, `OCI_REGISTRY_PULL_USERNAME`, and `OCI_REGISTRY_PULL_TOKEN` and passes three Boolean results to the runner. **Secret values never enter the validation process.**

When the project contract enables remote deployment, all three repository secrets are required. `bluegreen secrets plan` determines the requirement from the same declarative contract; disabled remote deployments do not require these credentials. A missing required secret fails `repository-secrets`, which in turn fails the final `blue-green` check. The generated release workflow calls the same local reusable workflow before publishing, so releases are blocked by missing credentials as well. Forked PRs cannot access repository secrets; when remote deployment requires them, these checks intentionally fail closed.

`GITHUB_TOKEN` is provisioned automatically by GitHub, not manually configured as a repository secret. OpenBao is independent: pull requests validate OpenBao references while the trusted deployment host verifies actual secret availability with `bluegreen secrets check`. Branch protection or a ruleset must still mark the `blue-green` status check as required; GitHub Actions cannot set branch rules.
