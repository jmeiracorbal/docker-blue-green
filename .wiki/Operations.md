# Operations

## Install and enroll

Install the same published Blue-Green revision on the client and Linux deployment host. Review the [installer](https://github.com/jmeiracorbal/docker-blue-green/blob/main/installer.sh) and [platform matrix](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/installation.md) before running privileged commands. Supported server platforms require systemd, Docker Engine and Compose v2; macOS and WSL are client targets.

Configure DNS, verified SSH, shared Edge and OpenBao on the server. Register the project with the server CLI:

```bash
sudo bluegreen server invite myapi
```

On the developer workstation, run the native adoption and validation commands from the application repository:

```bash
bluegreen init
bluegreen configure
bluegreen config check
bluegreen doctor
```

When the project declares secrets, use `bluegreen secrets import --env-file .env` to seed values directly into OpenBao. Configure the required Actions repository secrets and publish a GitHub Release from the validated commit.

## Diagnose and recover

| Operation | Purpose |
| --- | --- |
| `bluegreen doctor` | Diagnose the static project contract offline |
| `bluegreen config check` | Validate canonical configuration |
| `bluegreen secrets plan` | List declared secret requirements without values |
| `bluegreen version` | Inspect the installed engine release and source revision |
| `bluegreen recover --project myapi --env-file .env` | Reconcile interrupted deployment state on the host |
| `bluegreen rollback --project myapi --env-file .env` | Switch to the retained application slot |

After an uncertain deployment, consult the structured diagnostic and recover on the authorized host. Verify real application endpoints and persistent infrastructure separately.

## Engine upgrades

A published release provides platform-specific executables and a checksum manifest. The installer refuses to silently replace a different installed engine. Upgrade the server explicitly: download the intended binary and manifest, verify checksum and embedded revision, replace the binary atomically with administrator authorization, then verify it. Use the same immutable revision in generated workflows and on the server. Do not reinstall Docker or OpenBao to upgrade the executable.

See the [server operations guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/skills/blue-green-server/SKILL.md) and [getting started guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/getting-started.md).
