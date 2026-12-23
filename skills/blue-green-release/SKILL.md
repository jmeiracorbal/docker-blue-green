---
name: blue-green-release
description: Publish a Blue-Green release and troubleshoot it. Use when cutting a release, when the release workflow fails at validate, publish, discover or deploy, when a pushed tag did not deploy, when images cannot be pulled, when jobs stay queued, or when the engine revision pinned in the workflows differs from the server.
---

# Releasing with Blue-Green

A release is the unit of deployment. **Publishing a GitHub Release** triggers
the generated `release.yml`: validate, then publish (one image per service with
a `build`), then deploy over SSH. A bare tag does not trigger it.

## Release

1. `bluegreen doctor` and `bluegreen config check` are clean on the branch.
2. Merge to the default branch through the required `blue-green` check.
3. Create the release from the default branch commit (with the user's go-ahead):
   `gh release create vX.Y.Z --target <full 40-char SHA> --title vX.Y.Z --notes "..."`.
   `--target` rejects abbreviated SHAs.
4. Watch it: `gh run watch <run-id> --exit-status`. Do not trust a pipe such as
   `| tail`; it masks the exit code.
5. Verify the service from outside (health endpoint and public URL), not only
   the workflow status.

## A failed release

The release and tag already exist but nothing was deployed. Do not reuse the
tag. Fix the cause, merge, and publish a new version. Leave the failed release
or delete it deliberately with the user's approval.

## Engine revision lockstep

The deploy job runs `bluegreen version --require-revision <engine_ref>` on the
server. The server binary must be built from **exactly** the commit pinned in
the project's workflows. Any engine change, even a workflow-only one, means:

1. publish an engine release,
2. upgrade the server binary (`blue-green-server`),
3. in every consuming repository run `bluegreen configure --dir .` with the new
   CLI, which rewrites every `uses: …@SHA` and `engine_ref`, then merge,
4. only then publish project releases.

A project still pinned to the old commit cannot deploy to an upgraded server.
`bluegreen doctor` warns when the installed CLI and the pins differ.

## Failure guide

| Symptom | Cause and action |
| --- | --- |
| `discover` fails with a context error | the build context is invalid or escapes the repo; run `bluegreen doctor`. If a valid root context is rejected, the pinned engine is too old: upgrade the engine |
| `repository-secrets` fails | one of `SERVER_SSH_PRIVATE_KEY`, `OCI_REGISTRY_PULL_USERNAME`, `OCI_REGISTRY_PULL_TOKEN` is missing in the repository; set them (values via stdin, never in the command line) |
| jobs stay queued | no runner has every label in `ci.runner_labels`; register a runner or fix the labels |
| image pull `denied` on the server | the registry pull token is wrong or lacks read access to the packages; validate with a `docker login` before storing it |
| `does not match required revision` | server binary and `engine_ref` differ; see lockstep above |
| deploy fails reading secrets | OpenBao is sealed or the values were never imported; see `blue-green-secrets` and `blue-green-server` |
| new slot never healthy | the service healthcheck fails; read the container logs on the server; the previous slot keeps serving |
| tag exists but no deploy | the release was not *published*, or the workflow never ran; check Actions |

## Rollback

`bluegreen rollback --dir . --project NAME` restores the previous release on a
host; `bluegreen recover` resolves an interrupted transaction. Both act on the
server and need the user's go-ahead.
