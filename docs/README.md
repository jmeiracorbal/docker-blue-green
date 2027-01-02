# Project integration and deployment lifecycle

[Main README](../README.md) · [Getting started](getting-started.md) · **English** · [Español](README.es.md) · [Secrets lifecycle](secrets.md) · [Shared Edge](edge.md)

This guide describes the **implemented** integration flow for a Docker Compose application, from its first `bluegreen init` through CI, OCI image publication, optional SSH deployment, Edge route switching and rollback. GitHub Actions validation does **not** itself deploy containers or prove production health.

For installation and onboarding, see [Getting started](getting-started.md).

## 1. Preconditions and ownership

The developer needs Git, Bash, curl, Docker Compose v2 for importing an existing Compose project, and the installed Blue-Green client. Go is needed only for source builds. The repository owns its application, long-lived infrastructure and declarative ingress. `docker-blue-green` owns the generated deployment contract and workflows; on the destination Docker host it manages a **single shared Edge/Caddy** installation for all projects.

The deployment server must be Linux AMD64 or ARM64 with local Docker Engine, Docker Compose v2 and systemd. The installer currently implements Debian 12/13 and Ubuntu 22.04/24.04/26.04; Ubuntu 24.04 is covered by the native acceptance matrix. macOS and WSL are client targets, not deployment hosts. See the [platform compatibility matrix](installation.md#supported-platforms) for validation status and planned distributions. The [one-line installer](../README.md#installation) requires an explicit `--client` or `--server` mode and selects the latest stable release by default, the latest published prerelease with `--canary`, or an exact tag with `--version TAG`.

Docker host configuration, TLS state and any OpenBao installation are not created by a pull-request validation. If a different Caddy instance already owns ports 80/443, it requires a controlled handover; the engine does not silently adopt it.

## 2. Initialize an existing application

Example initial Compose definition (application and persistent database):

```yaml
services:
  api:
    build: .
    ports:
      - "8080:8080"
  postgres:
    image: postgres:17
    volumes:
      - postgres_data:/var/lib/postgresql/data

volumes:
  postgres_data:
```

Install the client from the same published engine release as the server. On Linux, macOS or WSL, run as your normal user, without sudo. Ensure `$HOME/.local/bin` is on your shell PATH. Use `--canary` for prereleases (requires jq) or `--version TAG` for an exact release. No Go compiler or server provisioning is required.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | bash -s -- --client
bluegreen init
```

`bluegreen init` discovers the existing Compose file and asks whether each service belongs to the versioned application or persistent infrastructure. In this example, classify `api` as application and `postgres` as infrastructure. For automated initialization:

```bash
bluegreen init --dir . --app api --infrastructure postgres
```

The initializer generates:

```text
deploy/
├── bluegreen.yml
├── compose.yml
└── infrastructure/
    └── compose.yml
.github/
├── blue-green.env
└── workflows/
    ├── blue-green.yml
    └── release.yml
.env.example
```

The `infrastructure/compose.yml` file is omitted when there are no persistent services. The original application source and its Compose definition remain separate; the initializer does not start containers and refuses to overwrite generated files that have been customized.

## 3. Configure the declarative contract

Complete the guided configuration:

```bash
bluegreen configure
bluegreen config check
bluegreen secrets plan
```

For a non-interactive setup, the same configuration can be supplied explicitly:

```bash
bluegreen configure \
  --project myapi \
  --host api.example.com \
  --service api \
  --port 8080 \
  --registry-host ghcr.io \
  --registry-repository company/myapi \
  --registry-username company \
  --ci-runner-labels self-hosted,linux,x64,build
```

The project identity, registry destination, lifecycle operations, optional SSH deployment target and OpenBao references belong to `deploy/bluegreen.yml`. Public ingress belongs **only** to the Compose extension `x-bluegreen.ingress` in `deploy/compose.yml`:

```yaml
x-bluegreen:
  ingress:
    - host: api.example.com
      service: api
      port: 8080
```

The generated application Compose attaches the exposed service to the external `DEPLOY_NETWORK` with a slot-specific alias (`${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api`). An explicitly exposed persistent service uses `shared: true` and a stable infrastructure alias. Databases and queues are **not** automatically exposed.

For SSH deployment, configure the verified host, user, port and SSH `known_hosts` **public** host key using `bluegreen configure --deploy-host ... --deploy-user ... --deploy-port ... --deploy-known-hosts ...`. Do not add private keys to the repository.

New releases use contract `version: 2`. Run the updated client's `bluegreen configure` to explicitly update an existing project and reconcile its managed workflow pins. The edit is validated before persistence: built infrastructure services must declare their release image variable. A retained version 1 bundle is not rewritten or accepted as a new release. Local and remote deployments enforce the same current admission rule. If a version 1 working tree has infrastructure hooks, review their intended execution modes, set `version: 2` and declare any `lifecycle.one_off_services` before running configure; an ambiguous mode is not inferred.

## 4. Prepare GitHub Actions and branch protection

`bluegreen init` creates `.github/workflows/blue-green.yml` and `.github/workflows/release.yml` automatically. It also generates `.github/blue-green.env` with **synthetic, non-secret values** used to validate Compose in CI. Review and commit these generated files with the deployment contract.

If remote deployment is enabled, add the following **GitHub Actions repository secrets** under *Settings → Secrets and variables → Actions*:

| Name | Purpose |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | SSH identity for the destination server |
| `OCI_REGISTRY_PULL_USERNAME` | OCI registry reader identity |
| `OCI_REGISTRY_PULL_TOKEN` | OCI registry read token |

The current generated gate requires all three when remote deployment is enabled. `GITHUB_TOKEN` is provided automatically by GitHub for GHCR publishing; it is **not** a manually created repository secret. The validation verifies **presence**, not whether SSH authentication or registry authorization will succeed.

To actually prevent merging when checks fail, configure a GitHub branch ruleset / branch protection for the default branch and require the status check named **`blue-green`**. Generating the YAML alone does not change branch protection.

`OpenBao` is separate: PR validation checks the *declared references* but never reads or provisions real KV values. Live OpenBao availability is checked in the trusted deployment environment using `bluegreen secrets check`.

### Git submodules

If a build context lives in a Git submodule, set `submodules: true` on the calls to `validate-consumer.yml`, `publish-images.yml` and `deploy-remote.yml`. Nested submodules are not checked out. For a private submodule, pass a `GIT_SUBMODULE_PULL_TOKEN` secret with read access to both the project and the submodule repository.

### Optional OpenBao application secrets

The server installer provisions managed OpenBao by default, or enrolls an external instance. Application secret consumption is opt-in. The server is provisioned first; the administrator invites the project, the developer connects and declares dotenv references before the PR, and seeds values locally after merge. See the [onboarding guide](getting-started.md) and [secrets lifecycle](secrets.md) for the complete flow, environment/file delivery, rotation and rollback. GitHub repository secrets are separate.

### CI runner selection in the project contract

Runner labels belong to the single `deploy/bluegreen.yml` configuration, not to a specific application or CI provider:

```yaml
ci:
  runner_labels:
    - self-hosted
    - linux
    - x64
    - build
```

For automation, `bluegreen configure --ci-runner-labels self-hosted,linux,x64,build` persists the same setting. `bluegreen config check` rejects empty, malformed and duplicate labels; `bluegreen config export` exposes the non-secret CI selection. When `ci` is absent, the currently generated workflows retain their existing runner behavior.

The reusable workflows accept `runner_labels_json` as a JSON array. `bluegreen init --ci-runner-labels ...` generates both the project contract and runner-aware workflows; `bluegreen configure --ci-runner-labels ...` reconciles existing managed `release.yml` and `blue-green.yml` automatically. It selects all five jobs, including local repository-secret and status-gate jobs, and reconciles all engine pins to the revision embedded in the installed executable, even when custom runners are absent. Custom jobs and unrelated fields are preserved; an unrelated or modified managed workflow fails explicitly rather than being overwritten. The existing hosted-runner behavior remains unchanged when `ci` is absent. The update is idempotent.

Only trusted application code should execute on persistent self-hosted runners; the runner must provide Go, Docker Compose, Git, SSH and OCI build tooling.

## 5. What happens on a pull request?

```mermaid
flowchart TD
    A[Developer opens PR] --> B[Validate files and Compose]
    A --> C[Check required GitHub repository secrets]
    B --> D{blue-green check}
    C --> D
    D -->|Success| E[Merge allowed by branch ruleset]
    D -->|Failed or skipped| F[Merge blocked by branch ruleset]
```

The reusable validation checks the expected files, the `bluegreen.yml` contract, `x-bluegreen.ingress`, exported route declarations, OpenBao reference structure, and both application/infrastructure Compose manifests (when applicable). The independent `repository-secrets` job evaluates GitHub secret-presence expressions as booleans; secret **values are not delivered to the validation runner**. The final `blue-green` job fails if either prerequisite fails or is skipped.

For a forked PR, required repository secrets are not exposed by GitHub. A deployment-enabled project therefore fails closed. Do not replace missing credentials with placeholder production values.

**A green PR check does not mean the application has been deployed or its healthchecks have been executed.**

## 6. Release, publication and optional remote deployment

After an accepted change is merged, publishing a **GitHub Release** invokes the generated `release.yml` workflow. It calls the same local `blue-green` gate before publishing. If validation fails, publication stops.

```mermaid
flowchart TD
    A[GitHub Release published] --> B[blue-green validation gate]
    B -->|Failed| X[Stop publication]
    B -->|Passed| C[Build versioned OCI images]
    C --> D[Push images and record immutable digests]
    D --> E{Remote deployment enabled?}
    E -->|No| F[Images published; no server changes]
    E -->|Yes| G[Transfer bundle over verified SSH]
    G --> H[Reconcile shared Edge and project infrastructure]
    H --> I[Prepare inactive Blue or Green slot]
    I --> J[Lifecycle operations and Docker healthchecks]
    J --> K{Ready to switch?}
    K -->|No| L[Keep previous traffic route]
    K -->|Yes| M[Update project Caddy fragment]
    M --> N[Validate and reload central Caddy]
    N --> O[New slot serves traffic]
```

The release workflow builds services that have Compose `build` definitions, publishes their tagged OCI images and captures digest-pinned references. When SSH deployment is enabled, the reusable deploy workflow transfers the bundle and digest manifest, derives deployment settings from the public contract, and executes `/usr/local/bin/bluegreen` on the host only when its revision matches the workflow.

On the host, the engine reconciles shared Edge idempotently; each application owns just its `apps/<project>.caddy` fragment. Traffic switches only after the inactive slot and declared lifecycle checks succeed. Failed route publication attempts restore the previous Caddy configuration. Persistent infrastructure is not recreated per slot.

**Host prerequisites:** Docker/Compose, compatible shared Edge configuration, server-local non-secret `.env`, registry access, healthchecks, storage volumes and (if used) scoped OpenBao credentials and secret delivery. CI does not install these prerequisites or migrate an independently managed proxy.

## 7. Rollback and operational limits

After a successful deployment, the former active slot is retained for a controlled rollback until it is reused:

```bash
bluegreen rollback --dir . --project myapi --env-file .env
```

Run this on the authorized deployment host, not in the PR validator. A rollback switches application routes; it does **not** undo database migrations, external side effects, persistent storage writes or OpenBao secret rotations. Database changes must remain compatible across both slots.

**Image retention:** set `retention.images` in `deploy/bluegreen.yml` to a nonnegative integer (default `0`; explicit null is invalid). Zero retains one complete generation for blue and one for green when both slots exist; positive values keep that many extra committed generations, without extending rollback. Each generation includes all application, persistent and one-off infrastructure images, including external images. External tags are resolved to immutable digests by native Compose before acquisition and recorded with the release identity. A same-release retry uses the recorded references, not a new tag resolution. The engine tracks exact evicted references and images actually acquired by abandoned deployments, not pre-existing images merely named by a failed release. It verifies all retained and pending project references and all Docker containers. The shared server is explicitly bound to its local Docker daemon by native server configuration, which provisions the durable metadata volume `bluegreen-host-scope`. Reconcile server configuration once when upgrading an existing installation; a deployment does not create missing scope metadata or accept a foreign daemon or directory. Only unreferenced recorded digests are removed, without force. Independently tagged local image IDs remain protected and their candidates stay durable. Cleanup failures after cutover leave traffic committed and are retried by the same release or `bluegreen recover`. No registry deletion is performed. External digest resolution survives explicit recovery in one bounded journal record and is reused for the exact release and bundle. Stable maintenance removes only verified obsolete infrastructure containers no longer declared by either retained slot, without deleting volumes or networks. Current image evidence is versioned and complete; historical unversioned state is read only under its original identity. New releases use `APP_IMAGE`, never `APPLICATION_IMAGE` for service `app`.

**Immutable deployment contracts and slot isolation:** Validation now requires the application Compose project name `${PROJECT_NAME}-${DEPLOYMENT_SLOT}`, a digest-injected image variable for every versioned service, an enabled healthcheck, and no published host ports, fixed container names, host network mode, writable host bind mounts or externally shared named volumes in those services. The initializer does not invent framework-specific healthchecks: each project must declare its own probe. Release image digests must cover every application service. The engine retains an immutable, content-addressed copy of the complete `deploy/` directory for each active and rollback-ready release and uses that copy for subsequent Compose operations and health checks. Manual changes to Compose require a new release version; OpenBao-only reconciliation remains pinned to the active contract. These snapshots do **not** version host volumes, external side effects, or files outside `deploy/`. A host with legacy active state and no retained bundle must be explicitly migrated before deploying a replacement.

Use `bluegreen config check` for the local contract and `bluegreen secrets plan` to list non-sensitive requirements. Real SSH credentials, OpenBao provisioning, server networking, TLS and production migration must be verified in their own trusted environment.

### Transaction recovery

Every actual deployment recreates the inactive application containers, even when their image is unchanged, to bind the correct retained secret snapshot. Exact unchanged deployments do not recreate containers. The engine records a durable transaction in the existing `.bluegreen/state.json` before any inactive-slot mutation. The record includes the immutable target bundle, release manifest, lifecycle hash and secret snapshot identity. Both deployment and rollback record the switching phase before changing Caddy; the stable active/previous identities are committed only after Caddy acknowledges the reload. A matching route file alone does not prove that the running Caddy process applied it.

With two slots, a third deployment (including a credential rotation) must reuse the previous slot. Its prior rollback record is invalidated **before** mutation. A failed preparation must not advertise that overwritten release as a rollback target. After a successful cutover, the former active slot becomes the new previous release. Deployment, rollback and migration all check the actual local immutable OCI image IDs, Compose project/service labels, running state and health of application containers. New deployments also verify all persistent infrastructure against its effective Compose project `${PROJECT_NAME}-infrastructure`, immutable release references and actual container identity. A declared healthcheck must report healthy; without a probe, running with no health status is acceptable. Infrastructure is checked before dependent hooks and again before cutover. Hooks must resolve to the authorized local immutable image, exit successfully and leave the image identity unchanged. Rollback and automatic secret reconciliation verify the application slot, not a historical shared infrastructure image.

If the command was interrupted or its result is uncertain, run on the deployment host:

```bash
bluegreen recover --dir . --project myapi --env-file .env
```

Recovery deterministically restores the last committed traffic using the retained bundle and snapshot, confirms Caddy's live reload, and removes only the abandoned inactive application project of an interrupted deployment. It does not remove volumes, revert shared infrastructure images or external side effects, rerun lifecycle hooks, fetch new secrets, or change another project's routes. Subsequent stable maintenance removes verified obsolete infrastructure containers no longer declared by either retained slot. An interrupted rollback retains both recorded releases. Only after recovery succeeds is the journal cleared and obsolete artifacts pruned. If there was no committed initial release, recovery withdraws the uncommitted routes. A failed recovery leaves the journal intact; if the retained release cannot safely receive traffic, required artifacts are missing or a route conflicts with another project, recovery fails closed. Repeating `recover` after a committed transaction does not reverse it; repeating `rollback` itself requests a new rollback.

Deploy and rollback recover an incomplete transaction before beginning another operation. The same deployment lock also protects recovery, migration and automatic reconciliation. A stable pre-journal state remains readable; an interrupted state written by an older engine lacks the complete journal and is rejected. Before upgrading the engine, finish or explicitly resolve any outstanding old operation and verify the actual slots and routes. The two-slot model cannot guarantee a third simultaneously rollback-ready release, and Docker/Caddy/state are not a distributed ACID transaction.

### Migrate a legacy installation

Run the migration on the deployment host before enabling the new engine in its deployment workflows. Stop concurrent administrative operations. Preserve the deployment state, local environment and existing secret snapshots. Obtain independently authenticated archives of the exact deployed `deploy/` trees for the active release and, if recorded, the previous release. Preserve file permissions and relative paths; place the archives outside the deployment root.

The following command computes the bundle identity from the **authenticated archive**, not from the mutable incoming directory:

```bash
bluegreen migrate digest --dir /trusted/archive/v1
```

Verify the release version and SHA-256 against the trusted archive or release inventory before transferring it to the host. A freshly computed digest of an unverified copy does not prove historical provenance. The engine cannot reconstruct lost files or authenticate an archive's association with a historical deployment on its own.

```bash
bluegreen migrate --dir /srv/myapi --project myapi --env-file .env \
  --active-dir /trusted/archive/v2 --active-version v2 --active-sha256 "$ACTIVE_SHA256" \
  --previous-dir /trusted/archive/v1 --previous-version v1 --previous-sha256 "$PREVIOUS_SHA256"
```

Supply the three previous-release arguments whenever state records a previous release; omit them only for an installation with no previous release. The migration locks the existing state, checks the historical release identities, lifecycle, routes, image inventory and retained secret snapshot files, verifies the archive content and checks the running containers in each recorded slot against the local immutable OCI image IDs and health. It publishes the bundles before replacing state in one durable write. It does not pull images, recreate containers, rotate secrets, run lifecycle hooks or change Edge routing. Retrying with the same evidence is safe while the recorded versions remain unchanged.

If a historical contract cannot be authenticated, a recorded slot is missing or unhealthy, an old contract fails the current isolation checks, or a required secret snapshot is missing, migration fails closed. Restore the verified prerequisites before retrying; there is no implicit adoption of the mutable `deploy/` directory or invented rollback history. If a host loses power after bundle publication but before state replacement, verified content-addressed bundles may be reused on retry. This procedure does not restore external volumes, host-local files or secret values.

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
application Compose file, or be an infrastructure service that declares a
`build` (see [Infrastructure images](#infrastructure-images-built-from-the-repository)),
and be present in the release's digest-pinned image set. The CLI passes the configured executable and argument list directly
to Docker Compose, without invoking a shell on the deployment host.

Execution order:

1. Recover any interrupted transaction, validate the immutable contract, prepare the OpenBao snapshot, and durably register the new operation before inactive-slot mutation. Reconcile shared Edge and infrastructure.
2. Pull the immutable application images. For new application releases,
   run `before_start` steps sequentially, each in an ephemeral container
   belonging to the inactive slot's Compose project, or to the infrastructure
   Compose project when the step names a built infrastructure service.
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

## Infrastructure images built from the repository

A shared service in your Compose file normally names an image that already
exists, such as `image: postgres:17-alpine`. When the repository owns the image
(a customised database, or the image that applies the schema), give the
service a `build`. `bluegreen init` classifies it as infrastructure and
generates the rest; the engine then builds, versions and deploys the image with
every release, like an application image:

```yaml
services:
  postgres:
    image: postgres:17-alpine
  schema:
    build: ./database
```

- Build contexts follow the same rules as for applications: literal
  repository-local paths and no `build.args`. `init` rewrites them relative to
  `deploy/infrastructure/`.
- A changed image is a new digest and is deployed with the next release; an
  unchanged one is not recreated. The service name cannot also name an
  application service.
- External tags are resolved to immutable digests by native Compose. All
  application and infrastructure images use one durable acquisition transaction,
  with the explicit `missing` policy and one generation retention inventory.
  Infrastructure starts with `--no-build --pull never`; nothing is built on the
  deployment host.
- Infrastructure services are persistent by default, even when they have a
  lifecycle hook. A service that must execute only as a task is explicitly
  listed in `lifecycle.one_off_services` and must have a resolved immutable image
  and at least one declared hook. The single verified maintenance operation
  removes obsolete infrastructure containers without deleting volumes.
  Reclassification is rejected while either retained slot requires the
  persistent service. The engine excludes one-off services from persistent
  startup and runs their hooks in the
  declared stages. Other services must not depend on it through Compose startup
  dependencies. A one-off service cannot expose persistent ingress. When
  one-off services exist, infrastructure includes and extends are rejected
  because dependency declarations must be directly inspectable:

```yaml
lifecycle:
  one_off_services: [schema]
  before_start:
    - service: schema
      entrypoint: /app/migrate
      args: [--non-interactive]
      timeout_seconds: 300
```

A failing step aborts the deployment without touching routing, and the same
idempotency and rollback limits described above apply. Credentials for the
service come from the infrastructure OpenBao references.

## Related references

- [Main project README](../README.md)
- [Secrets lifecycle (GitHub and optional OpenBao)](secrets.md)
- [Shared Edge architecture](edge.md)
- [Remote end-to-end fixture](../tests/fixtures/remote-e2e/README.md)
- [Reusable consumer validation](../.github/workflows/validate-consumer.yml)
- [CLI and workflow smoke tests](../.github/workflows/test-cli.yml)
- [Spanish edition](README.es.md)
