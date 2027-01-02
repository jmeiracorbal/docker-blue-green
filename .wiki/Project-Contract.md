# Project contract

## Managed files

A project adopts Blue-Green through the native CLI. The generated structure includes:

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

The infrastructure Compose file is optional. `deploy/bluegreen.yml` is the canonical project settings document: project identity, registry, CI runner selection, optional SSH target, lifecycle and OpenBao references. Compose owns services, networks, volumes and healthchecks. Ingress is declared only in the application Compose extension `x-bluegreen.ingress`. CI's dotenv file contains non-secret validation values, never production credentials.

## Contract version

New releases require `version: 2` in `deploy/bluegreen.yml`. Local and SSH deployment use the same release admission rules. For an existing working tree, run the current client’s `bluegreen configure` to validate and update the contract and its managed workflow revisions together. A built infrastructure service must declare its release-managed image variable before configuration can be updated. Previously committed version 1 bundles are verified according to their recorded declaration; they are not accepted as new release input. An immutable historical bundle is never rewritten by configuration. Image variables follow the single `<SERVICE>_IMAGE` convention (`APP_IMAGE` for `app`). Existing working trees using the former `APPLICATION_IMAGE` spelling must rename it in Compose and environment declarations before publishing a new release. Authenticated historical bundles are read without injecting the retired variable or executing their Compose configuration.

## Application and infrastructure

Application Compose uses the slot-specific project name `${PROJECT_NAME}-${DEPLOYMENT_SLOT}`. Each application service needs a build, a release-supplied image reference and a real healthcheck. The engine rejects fixed container names, published host ports and other declarations that break slot isolation. An application may access explicitly declared shared project networks; persistent resources belong in infrastructure.

A shared service with a repository build also participates in immutable image publication. Its image is supplied through the release variable derived from the service name; build contexts are resolved relative to its declaring Compose file. External images without a build remain infrastructure dependencies. Build contexts and Dockerfiles must be repository-local and valid; remote or unsupported build configurations are rejected.

```yaml
services:
  database:
    build:
      context: ../..
      dockerfile: Dockerfile.database
    image: ${DATABASE_IMAGE}
```

This illustrates only an infrastructure service declaration, not a complete Compose file. Service names participating in release publication must not collide across application and built infrastructure.

## Git submodules

When a build context lives in a Git submodule, set `submodules: true` in the calls to the reusable validation, image publication and remote deployment workflows. Only direct submodules are checked out. For private submodules, provide `GIT_SUBMODULE_PULL_TOKEN` as a workflow secret with read access to the project and the submodule repository. Checkout does not persist Git credentials. See the [integration guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/README.md#git-submodules).

## Image retention

```yaml
retention:
  images: 0
```

The optional nonnegative integer (explicit null is invalid) counts extra committed image generations beyond the two slots. Zero means one generation for blue and one for green when both exist, with no additional history. A positive value keeps additional committed generations, not additional rollback slots. See [Recovery and image lifecycle](Recovery-and-Image-Lifecycle). Release images must be valid digest-qualified Docker references. The engine canonicalizes them using Docker's reference parser, preserving registry identity. Each generation includes application and all project infrastructure images, including external image references resolved to immutable OCI digests before acquisition. Shared server services such as Edge are outside the project release.

## Lifecycle

Lifecycle hooks are declared as service, entrypoint, argv and a bounded timeout. They run through Compose rather than through an application-specific host script. Operations can execute before application startup or before traffic switching. They must be idempotent and safe to retry; database and external effects are not reverted by slot rollback.

All project infrastructure must resolve to Compose project `${PROJECT_NAME}-infrastructure` and its release-supplied image reference. Persistent infrastructure containers are checked for matching image identity, project and service labels, running state, and health. A declared healthcheck must succeed; services without a probe may report no health status. Infrastructure services are persistent unless explicitly listed in `lifecycle.one_off_services`. A persistent service may also run a lifecycle hook without being excluded from normal startup. A one-off service may use a built or external infrastructure image and must have at least one declared lifecycle operation. Both kinds are pinned and acquired by the same transaction.

```yaml
lifecycle:
  one_off_services: [schema]
  before_start:
    - service: schema
      entrypoint: /app/migrate
      timeout_seconds: 300
```

The engine validates the execution plan before deployment mutation. It verifies retained plans, uses the single verified maintenance operation to remove obsolete infrastructure containers before one-off execution without deleting their volumes, pulls release images, starts persistent infrastructure and runs hooks in their declared order using ephemeral containers. A persistent service cannot be reclassified as one-off while either retained slot requires it. A service cannot depend on a one-off service through Compose startup dependencies; one-off services cannot expose persistent ingress. Includes and extends in infrastructure are rejected when one-off declarations prevent the engine from establishing the complete dependency graph locally. Tasks that need persistent services can depend on them, but tasks are scheduled only through explicit lifecycle stages.

When upgrading a version 1 working tree containing infrastructure hooks, review the intended execution mode, set `version: 2` and explicitly list the one-off services before running `bluegreen configure`. No historical mode is inferred. Existing retained bundles are not rewritten.

## Validation

Use `bluegreen config check` and `bluegreen doctor`. The generated validation and publication workflows use the same pinned engine. The PR gate checks the static contract, Compose and required repository-secret presence; it neither accesses production SSH nor proves production health.

For the full declarative contract and command reference, see [Deployment guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/README.md) and [Doctor](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/doctor.md).
