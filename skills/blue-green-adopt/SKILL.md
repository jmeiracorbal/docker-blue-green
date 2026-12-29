---
name: blue-green-adopt
description: Adapt an existing application to Blue-Green. Use when introducing Blue-Green into a repository, running `bluegreen init`, converting build-time configuration (build args, NEXT_PUBLIC_* style variables, `.env` files) to runtime configuration, fixing build contexts, healthchecks or ingress, or replacing an older deployment script or pipeline.
---

# Adopting Blue-Green

Blue-Green deploys immutable images. One image is built per service when a
release is published, and the same image runs in every environment. Everything
that differs between environments therefore has to arrive at runtime.

## Steps

1. Correct unsupported build paths and remove non-empty build arguments in the
   source Compose, then run `bluegreen init` (use `--app` and `--infrastructure`
   to classify services). It writes `deploy/` and the workflows.
2. Make each application service satisfy the contract (see below).
3. Run `bluegreen configure` for registry, runner labels, deployment host,
   routes and secret fields. Without a terminal pass them as flags (see
   `blue-green`, "Without a terminal").
4. Run `bluegreen doctor` and `bluegreen config check` until clean.
5. Remove the old pipeline and scripts in the same change, so there is one
   deployment system and no dead path.

## Service contract

- `image: ${SERVICE_IMAGE}` (upper snake case of the service name); the
  platform supplies the digest. Add `build:` so the release workflow builds it.
- A real `healthcheck`: traffic switches only after it passes.
- No `ports`, `container_name`, `network_mode`, privileged mode, or host PID/IPC.
  Public access is declared under `x-bluegreen.ingress` and served by the Edge.
- No writable host bind mounts and no shared named volumes: slots must not
  share state. Durable state belongs in infrastructure services.
- `name: ${PROJECT_NAME}-${DEPLOYMENT_SLOT}`.

## What init and configure do for you

- `init` rewrites build contexts, `env_file` and bind-mount paths to be relative
  to `deploy/`, and attaches to the Edge only the services that published
  `ports`.
- `configure --host HOST --service SERVICE --port PORT` writes the route and
  joins that service to the Edge network with its slot-aware alias, keeping its
  other networks. Declare the route instead of editing networks by hand.

## Images owned by infrastructure

A shared service in `deploy/infrastructure/compose.yml` that the repository
builds (a customised database, or the image that applies a schema) declares
`build` and `image: ${SERVICE_IMAGE}` like an application service; the release
builds and versions it. Its context is relative to `deploy/infrastructure/`.
A service that runs once and exits is not started with the infrastructure:
give it `profiles` and run it from `lifecycle.before_start`.

## Build contexts

Only literal, repository-local relative paths are supported. Before running `init`, remove non-empty build arguments and replace remote, absolute or interpolated build paths with repository-local paths. `init` rejects unsupported declared builds before writing the scaffold. `doctor`, `config check` and image publication use the same resolver and require a build definition for every application service.

Build contexts in `deploy/compose.yml` are relative to `deploy/`; Dockerfile
paths are relative to their build context. A project whose Dockerfile sits at `docker/Dockerfile` and builds
from the repository root uses `context: ..` and `dockerfile: docker/Dockerfile`.
The repository root is a valid context; paths that escape the repository, or
symlinks that do, are rejected. `bluegreen doctor` reports a context that
does not resolve and shows the path to write.

## Configuration: runtime, not build time

Published images are built without environment variables and without
`build.args`. Frameworks that inline variables at build time (for example
Next.js `NEXT_PUBLIC_*`) must read them at runtime instead:

- Read configuration through one server-side accessor that fails fast when a
  value is missing (`requireEnv`-style), never with silent defaults.
- Make the affected routes dynamic so they are not prerendered at build time,
  and pass public values to client components as props.
- Non-secret values: literals in the Compose `environment`. Secret values: an
  empty placeholder in Compose plus an OpenBao reference (see
  `blue-green-secrets`).
- Use one Dockerfile. Development can reuse it with a different `command`.
- Do not add defaults in `ARG`/`ENV`, fallbacks, or a second production image.

## Keep credentials out of images

Exclude `**/.env` and `**/.env.*` (keeping `!**/.env.example`) in the
`.dockerignore` of every build context. Otherwise a developer's local `.env` is
copied into the image, and the value silently wins over what the platform
injects. Without the leading `**/` the pattern matches only the root of the
context, so a nested `sub/.env.local` is still copied.

## Common mistakes

- Context written relative to the repository instead of `deploy/`.
- `${VAR}` in Compose with nothing providing it: it expands to empty.
- Healthcheck that passes while the service cannot serve (or one that needs a
  tool missing from the image, such as `curl` on Alpine; check the image).
- Platform variables defined by hand. `PROJECT_NAME`, `DEPLOYMENT_SLOT`,
  `DEPLOY_NETWORK`, `*_IMAGE`, `CADDY_*`, `HTTP_PORT`, `HTTPS_PORT` belong to
  the platform.
