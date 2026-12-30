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

New releases require `version: 2` in `deploy/bluegreen.yml`. Local and SSH deployment use the same release admission rules. For an existing working tree, run the current client’s `bluegreen configure` to validate and update the contract and its managed workflow revisions together. A built infrastructure service must declare its release-managed image variable before configuration can be updated. Previously committed version 1 bundles are verified according to their recorded declaration; they are not accepted as new release input. An immutable historical bundle is never rewritten by configuration.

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

## Lifecycle

Lifecycle hooks are declared as service, entrypoint, argv and a bounded timeout. They run through Compose rather than through an application-specific host script. Operations can execute before application startup or before traffic switching. They must be idempotent and safe to retry; database and external effects are not reverted by slot rollback.

In the current release, built infrastructure services referenced by lifecycle hooks are excluded from the initial infrastructure startup selection. When modeling a workload, distinguish persistent services from tasks that exit; do not assume that a hook on a built infrastructure service also leaves that service running.

## Validation

Use `bluegreen config check` and `bluegreen doctor`. The generated validation and publication workflows use the same pinned engine. The PR gate checks the static contract, Compose and required repository-secret presence; it neither accesses production SSH nor proves production health.

For the full declarative contract and command reference, see [Deployment guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/README.md) and [Doctor](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/doctor.md).
