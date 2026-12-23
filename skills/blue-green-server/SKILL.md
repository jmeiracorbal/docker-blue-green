---
name: blue-green-server
description: Operate the Blue-Green deployment server. Use when upgrading the server `bluegreen` binary, when OpenBao is sealed after a restart, when inviting a project, when changing the server hostname or ACME contact, when installing the server, or when `--require-revision` fails.
---

# Blue-Green server

One host runs the shared Edge proxy, a managed OpenBao and the deployment
account. Several projects can share it. All commands below act on the server and
need the user's go-ahead.

## Install and register

- Install: the Linux server installer (`installer.sh --server`), documented in
  the Blue-Green README. Review it before running it with administrator rights.
- Register a project: `sudo bluegreen server invite <project>`.
- Change the hostname, ACME contact or CI key: `sudo bluegreen server configure`,
  then issue new invitations. Repositories keep their contract unchanged unless
  the deployment host name in `deploy/bluegreen.yml` has to change.

## Upgrading the binary

The installer will not replace a different installed engine ("perform an
explicit upgrade"). Upgrade by hand and verify:

1. Download the target `bluegreen-linux-<arch>` and `SHA256SUMS` from the same
   release.
2. Check the checksum: `grep -E '^[0-9a-f]{64}  bluegreen-linux-amd64$' SHA256SUMS | sha256sum --check --strict`.
3. Install atomically: `sudo install -m 0755 -o root -g root FILE /usr/local/bin/.bluegreen.new && sudo mv -f /usr/local/bin/.bluegreen.new /usr/local/bin/bluegreen`.
4. Confirm: `bluegreen version --require-revision <full commit SHA>`.
5. Check the running projects: health endpoints and `docker ps`.

Every project's workflows must then be re-pinned to that same commit; see
`blue-green-release`.

## Sealed OpenBao

After the server restarts, OpenBao starts sealed and deploys that read secrets
fail. Unseal with the recovery material kept for the server:
`sudo bluegreen server openbao unseal --recovery-file <path>`. Never print or
copy that file. It must also be stored offline by the owner; losing it means
losing the secrets.

## Checking health

- Containers: `sudo docker ps` should show the Edge, OpenBao, each project's
  active slot and infrastructure healthy.
- Failed units: `systemctl --failed`.
- Public endpoints return 200 from outside.

## Cleaning up

Remove only what is verifiably unused: old containers and images of replaced
deployments, stale directories, orphan units. Never remove volumes named after
the platform's Edge or any project's infrastructure data (databases). Look at
what uses a volume (`docker ps -a --filter volume=NAME`) before deleting it, and
confirm the list with the user first.
