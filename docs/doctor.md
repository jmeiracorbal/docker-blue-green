# Diagnosing a project

```bash
bluegreen doctor [--dir PATH] [--json]
```

`doctor` reads the repository contract and reports every problem at once, each
with a check id, a severity and a `fix:` line. It is read-only and offline: it
does not inspect the server, the registry, GitHub secrets, DNS or runners. It
exits non-zero while any error remains, so it can gate scripts and agents.

`--json` prints `{status, summary: {errors, warnings}, findings: [...]}`, where
`status` is `ok`, `warning` or `error`. If the contract cannot be read at all,
only that cause is reported.

| Check | Reports |
| --- | --- |
| `contract` | unreadable `deploy/*`, missing healthcheck, published ports, `container_name`, `network_mode`, image not supplied by `${SERVICE_IMAGE}`, wrong project `name:` |
| `build-context` | missing build definitions, unsupported or invalid local build contexts or Dockerfiles; every application service must produce an immutable image |
| `build-args` | non-empty or invalid `build.args`, rejected by the same validation used for publication |
| `dockerignore` | a build context that does not exclude `.env*` at any depth |
| `interpolation` | `${VAR}` that nothing provides at release time |
| `secret-literal` | a secret with a literal value in Compose |
| `tracked-env` | an environment file tracked by Git |
| `workflow-pins` | workflows not pinned to one immutable engine commit, or different from the installed CLI |
| `env-file` | `env_file` pointing to a file that exists only on a workstation |

Each `workflow-pins` finding states its repair: pins that differ are re-pinned
with `bluegreen configure`; a mutable pin (`@main`) must first be replaced by
the full commit from `bluegreen version`; missing workflows are restored from
Git history or copied from `bluegreen init` in a temporary directory.

A `workflow-pins` difference between the installed CLI and the workflows is a
warning, not a defect: deployments require the server binary to match the
pinned revision exactly, so upgrade the server first and then run
`bluegreen configure` to re-pin.

# Agent skills

The [`skills/`](../skills) directory contains portable
[Agent Skills](https://skills.sh) that teach coding agents how to use
Blue-Green and how to resolve the problems above.

```bash
npx skills add jmeiracorbal/docker-blue-green
```

| Skill | Use |
| --- | --- |
| `blue-green` | contract, command map and rules; routes to the others |
| `blue-green-doctor` | run `bluegreen doctor` and fix what it reports |
| `blue-green-adopt` | adapt an existing application: contexts, runtime configuration, healthchecks |
| `blue-green-release` | publish releases, engine revision lockstep, failure guide, rollback |
| `blue-green-secrets` | OpenBao references, import, registry and repository secrets |
| `blue-green-server` | upgrade the binary, unseal OpenBao, invitations, cleanup |
