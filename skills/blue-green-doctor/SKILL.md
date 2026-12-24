---
name: blue-green-doctor
description: Diagnose a Blue-Green project with `bluegreen doctor`. ALWAYS use before committing changes to `deploy/` or the workflows, when `bluegreen config check` or CI validation fails, when a release fails at validate, publish or discover, or when the user asks whether a project is ready to deploy. Read-only and offline.
---

# Blue-Green Doctor

`bluegreen doctor` inspects the repository contract and reports every problem
at once, each with a stable check id, a severity and a `fix:` line. It changes
nothing and needs no network, server or secrets.

## Workflow

1. Run `bluegreen doctor` from the project root (`--dir PATH` otherwise).
   Use `--json` when you need to process the result; the shape is
   `{status, summary:{errors,warnings}, findings:[{check,level,subject,message,fix}]}`.
2. Fix every `error` first; the command exits non-zero while any remains.
   Apply the `fix:` line; do not improvise another repair.
3. Review each `warning`. They are real risks but may be intentional (for
   example a name that looks sensitive but is public).
4. Run `bluegreen doctor` again until `status` is `ok` or only accepted
   warnings remain.
5. Run `bluegreen config check` as the final gate.

## Checks

| Check | Meaning |
| --- | --- |
| `contract` | `deploy/*` cannot be read or violates slot isolation: missing healthcheck, published `ports`, `container_name`, `network_mode`, image not `${SERVICE_IMAGE}`, wrong `name:` |
| `build-context` | a build context does not resolve; contexts are relative to `deploy/`, so the repository root is `..` |
| `build-args` | `build.args` are not passed when images are published; read configuration at runtime instead |
| `dockerignore` | the build context does not exclude `.env*` at any depth (`**/.env`, `**/.env.*`), so a local checkout can bake credentials into the image |
| `interpolation` | a `${VAR}` that no one provides at release time becomes an empty string |
| `secret-literal` | a secret has a literal value in Compose (error when it is also declared in OpenBao) |
| `tracked-env` | an environment file is tracked by Git |
| `workflow-pins` | workflows are not pinned to one immutable engine commit, or differ from the installed CLI |
| `env-file` | `env_file` points to a file that exists only on a workstation |

## What doctor does not see

Server state, registry access, GitHub secrets, DNS and runners. For a failure
that doctor reports clean, continue with `blue-green-release` (workflow or
deploy failures), `blue-green-secrets` or `blue-green-server`.

## Rules

- `workflow-pins` has three different repairs; do not mix them up:
  - Pins differ from each other, or from the installed CLI: run
    `bluegreen configure --dir .` to re-pin. The server must run that same
    revision first (see `blue-green-release`).
  - A pin is mutable (`@main`, `engine_ref: main`): `configure` refuses it. Set
    every engine reference (`uses: …@REF`, `engine_ref`, `ENGINE_REF`) to the
    full commit printed by `bluegreen version`, then run `bluegreen configure`.
  - The workflows are missing: `configure` does not recreate them. Restore
    `.github/workflows` from Git history. If the project never had them, run
    `bluegreen init` in an empty temporary directory with the same Compose
    file, copy its `.github/workflows` over, then run `bluegreen configure`.
- Fix `contract` errors about an unfinished `deploy/bluegreen.yml` with
  `bluegreen configure` and its flags (see `blue-green`, "Without a terminal").
- Do not silence a check by weakening the contract (for example adding a dummy
  healthcheck). Make the service genuinely report readiness.
