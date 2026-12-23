---
name: blue-green
description: Entry point for Blue-Green, a declarative blue/green deployment system for Docker Compose projects (`bluegreen` CLI, `deploy/bluegreen.yml`, `deploy/compose.yml`). Use whenever a repository contains `deploy/bluegreen.yml`, the user mentions Blue-Green, `bluegreen` commands, slots, the Edge, or publishing and deploying releases through it. Routes to the specialised Blue-Green skills.
---

# Blue-Green

Blue-Green deploys a Docker Compose application into two alternating slots
(blue and green) behind a shared Edge proxy, and switches traffic only after the
new slot is healthy. The repository holds a declarative contract; GitHub
Actions publishes images and deploys; a server holds the Edge, the secret
store (OpenBao) and a deployment account.

## The contract

| File | Purpose |
| --- | --- |
| `deploy/bluegreen.yml` | project name, registry, CI runner labels, deployment host, OpenBao secret references |
| `deploy/compose.yml` | the application services, healthchecks and `x-bluegreen.ingress` routes |
| `deploy/infrastructure/compose.yml` | optional shared services (databases) that outlive slots |
| `.github/workflows/{blue-green,release}.yml` | generated; pinned to one engine commit |
| `.github/blue-green.env` | artificial placeholders for CI validation, never real values |

Never hand-write what a command generates. Change the contract with
`bluegreen configure`, regenerate workflows with `bluegreen configure`, and
check everything with `bluegreen doctor`.

## Command map

| Goal | Command |
| --- | --- |
| Diagnose a project offline | `bluegreen doctor [--json]` |
| Validate and inspect the contract | `bluegreen config check`, `bluegreen config export` |
| Create or edit the contract, re-pin workflows | `bluegreen configure` |
| Store secret values | `bluegreen secrets import --env-file FILE` |
| What CI will require | `bluegreen secrets plan` |
| Installed engine identity | `bluegreen version` |
| Server operations | `sudo bluegreen server configure\|invite\|openbao` |

## Without a terminal

`bluegreen configure` asks for missing values on a terminal. Agents and CI have
none, so pass every value as a flag; nothing is prompted when all are given:

```bash
bluegreen configure --dir . --project NAME \
  --host HOST --service SERVICE --port PORT \
  --registry-host HOST --registry-repository NAMESPACE/NAME --registry-username USER \
  --deploy-host HOST --deploy-user USER --deploy-port 22 \
  --deploy-known-hosts "HOST ssh-ed25519 KEY" \
  --ci-runner-labels self-hosted,linux
```

- `--project` starts with a lowercase letter and then uses lowercase letters,
  digits, `-` or `_`.
- `--deploy-disabled` turns remote deployment off instead of the `--deploy-*` flags.
- When a local `.env` exists and no secrets are declared, `configure` asks
  `Declare fields from the local .env? (yes/no)`. Answer on stdin
  (`echo no | bluegreen configure --dir .`) or declare them with
  `--env-file FILE --env-service SERVICE`.
- Once a project is configured, `bluegreen configure --dir .` with no flags
  only re-synchronizes the generated workflows with the installed CLI.

## Which skill

- Something looks wrong, or before opening a PR: `blue-green-doctor`.
- Adapting an existing application to Blue-Green: `blue-green-adopt`.
- Cutting a release, a workflow failed, or a deploy did not arrive:
  `blue-green-release`.
- Secrets, OpenBao values, registry tokens: `blue-green-secrets`.
- Server upgrades, sealed OpenBao, invitations: `blue-green-server`.

## Rules

- Blue-Green is a platform. Fix platform problems in the Blue-Green repository,
  and application problems in the application. Do not paper over either with a
  workaround, a fallback or a bridge script in the other.
- Never print, log, commit or invent secret values. Use the documented commands
  and the values the user already has.
- Server-changing and outward-facing actions (publishing a release, upgrading a
  server, deleting server data) need the user's explicit go-ahead.
