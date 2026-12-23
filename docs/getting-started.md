# Getting started with Blue-Green

[Main README](../README.md) · [Deployment lifecycle](README.md) · [Secrets lifecycle](secrets.md) · [Shared Edge](edge.md)

The server is configured first, independently of any project. Use the same published engine revision on the client and server.

## 1. Deployment server

Choose one infrastructure domain under your control, separate from application domains. For example:

| DNS A record | Destination |
| --- | --- |
| `bao1.example.net` | VPS 1 public IP |
| `app-a.example.org` | VPS 1 public IP |
| `app-b.example.org` | VPS 1 public IP |
| `bao2.example.net` | VPS 2 public IP |

Each VPS runs its own managed OpenBao instance; projects on the same host have separate roles and policies. Configure ports 80/443 for Edge and allow CI to reach SSH. Use the server IP or an independent DNS name for SSH.

Generate a dedicated CI key on a trusted administration machine and transfer only the public key:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/bluegreen-ci -N ""
scp ~/.ssh/bluegreen-ci.pub admin@SERVER_IP:~/
```

Keep the private key for the application's GitHub Actions secret. On the server, prepare a protected recovery directory:

```bash
sudo install -d -m 700 /root/bluegreen-recovery
```

Use the same published release for both installers (the commands below pin an example release). See [installation details](installation.md) for channel selection and platform support.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/v0.1.0-beta.5/installer.sh | sudo bash -s -- --server --version v0.1.0-beta.5
```

The installer configures the shared Docker, SSH, Edge and OpenBao infrastructure without asking for an application project. Select managed OpenBao (default) or an existing trusted HTTPS instance, and supply protected administrator recovery material or an administrator token file. The administrator retains the recovery material; it is not copied into engine state. The file must be available when issuing invitations.

Enter `bao1.example.net` for the managed public hostname, `/root/bluegreen-recovery/recovery.json` for the recovery file, `deploy` for the deployment account, the transferred public key path and your ACME email. Substitute your actual values.

When the client is ready, register an application and generate a one-use connection code:

```bash
sudo bluegreen server invite app-a
```

Transfer the code securely to the developer. It expires after 15 minutes and contains no reusable SecretID; OpenBao issues a different writer identity per invitation. Repeating an invitation does not replace the runtime reader identity.

## 2. Developer workstation

Install as your normal user. Git, Bash, curl and Docker Compose v2 are required; Go is not.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/v0.1.0-beta.5/installer.sh | bash -s -- --client --version v0.1.0-beta.5
cd app-a
bluegreen init
bluegreen configure
```

Classify application and shared infrastructure services, configure ingress, registry and SSH destination, and verify the SSH host key independently. If declaring a local dotenv file, select its service and paste the connection code when prompted. Blue-Green discovers the authenticated backend from the code and stores its address only in the protected local connection. The project contract contains a stable enrollment binding, independent of the public hostname. For explicit configuration use `configure --connect --env-file .env --env-service api` with the code on stdin, not in command arguments. Only the variable names enter the declarative contract. Repeat the declaration for other services as needed. Review generated Compose, shared networks, persistent volumes and healthchecks.

```bash
bluegreen config check
git add deploy/ .github/ .env.example
git commit -m "Configure Blue-Green deployment"
git push
```

Never add production dotenv files, connection codes or private keys to Git. Configure GitHub secrets before opening a PR and require the blue-green check before merging.

## 3. GitHub

Configure the repository Actions secrets before opening the PR:

| Name | Value |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | Full CI private key |
| `OCI_REGISTRY_PULL_USERNAME` | Registry reader username |
| `OCI_REGISTRY_PULL_TOKEN` | Registry read token (for GHCR, a classic PAT with read:packages and package access) |

GitHub provides `GITHUB_TOKEN` automatically for GHCR image publication. Open the PR, require the blue-green status check and merge the validated PR into main.

## 4. Developer workstation — seed values

```bash
bluegreen secrets import --env-file .env
```

The client uses the protected project connection, authenticates over HTTPS, confirms variable names, writes the declared values and revokes its temporary token. No OpenBao credential or URL is supplied by the user. For private certificates, establish trusted TLS at the operating-system level. No tracked file is modified. A project without application secret references skips this import.

## 5. Publish the release

Publish a GitHub Release from the merged main commit. The generated workflow validates the contract, builds and publishes immutable OCI images and invokes Blue-Green on the server through SSH. The engine resolves all declared secrets, prepares shared infrastructure, starts the inactive slot and switches Edge only when the application is healthy.

Each subsequent application release follows the same GitHub workflow. No manual deployment command is required. The previous application slot and its secret snapshot remain available for rollback until that slot is reused.

## Reconfigure the server

```bash
sudo bluegreen server configure
```

The existing desired configuration is loaded. The administrator can change the managed public OpenBao hostname, ACME contact, managed CI SSH key or protected administrator credential location, then confirm reconciliation of the entire server. Point the new DNS name to this host before applying. The server verifies Docker, SSH, Edge, the OpenBao backend and all enrolled project policies, reader identities, proxies and timers. It verifies the public HTTPS endpoint against the actual backend before committing. The previous configuration is restored if the transaction fails; an incomplete transaction blocks invitations until it is reconciled. Backend replacement, deployment account changes and network migration are not implicit configuration changes.

After a hostname change, developers obtain a fresh invitation with `sudo bluegreen server invite PROJECT` and consume it locally with `bluegreen configure --connect`. The same stable binding and local credential location are reused; the address changes only in the protected local connection. No Git contract, release bundle or secret values are rewritten. The old managed ingress is removed; there is no alias or endpoint fallback. If the managed CI public key changes, the corresponding GitHub Actions private key must be updated by its owner.

## Operations on the deployment server

As the deployment user:

```bash
cd ~/.local/share/docker-blue-green/app-a
bluegreen rollback --project app-a --env-file .env
bluegreen recover --project app-a --env-file .env
```

Rollback does not revert database schema, data, shared infrastructure credentials or external side effects. Keep database changes compatible with both slots. Recovery resolves interrupted application transactions. For managed OpenBao after a restart, the administrator runs `sudo bluegreen server openbao unseal --recovery-file FILE` with protected recovery material. See the [secrets lifecycle](secrets.md) for credential custody, delivery and rotation. An existing application with incompatible Compose interpolation, storage or proxy configuration requires explicit adaptation; the installer does not silently migrate it.
