# Getting started with Blue-Green

[Main README](../README.md) · [Deployment lifecycle](README.md) · [Secrets lifecycle](secrets.md) · [Shared Edge](edge.md)

The server is configured first, independently of any project. Use the same published engine revision on the client and server.

## 1. Deployment server

Point the application and managed OpenBao domains to the Linux host. Ports 80/443 must be available to Edge; CI must be able to reach SSH. Prepare a dedicated CI Ed25519 public key and keep its private key outside the server.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server
```

The installer configures the shared Docker, SSH, Edge and OpenBao infrastructure without asking for an application project. Select managed OpenBao (default) or an existing trusted HTTPS instance, and supply protected administrator recovery material or an administrator token file. The administrator retains the recovery material; it is not copied into engine state. The file must be available when issuing invitations.

Register an application and generate a one-use connection code:

```bash
sudo bluegreen server invite miapi
```

Transfer the code securely to the developer. It expires after 15 minutes and contains no reusable SecretID; OpenBao issues a different writer identity per invitation. Repeating an invitation does not replace the runtime reader identity.

## 2. Developer workstation

Install as your normal user. Git, Bash, curl and Docker Compose v2 are required; Go is not.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | bash -s -- --client
cd miapi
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

Open a PR. Never add production dotenv files, connection codes or private keys to Git. Require the blue-green check before merging.

## 3. GitHub

Configure the repository Actions secrets `SERVER_SSH_PRIVATE_KEY`, `OCI_REGISTRY_PULL_USERNAME` and `OCI_REGISTRY_PULL_TOKEN`. GitHub provides `GITHUB_TOKEN` automatically for image publication. Merge the validated PR into main.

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
cd ~/.local/share/docker-blue-green/miapi
bluegreen rollback --project miapi --env-file .env
bluegreen recover --project miapi --env-file .env
```

Rollback does not revert database schema, data, shared infrastructure credentials or external side effects. Keep database changes compatible with both slots. Recovery resolves interrupted application transactions. For managed OpenBao after a restart, the administrator runs `sudo bluegreen server openbao unseal --recovery-file FILE` with protected recovery material. See the [secrets lifecycle](secrets.md) for credential custody, delivery and rotation. An existing application with incompatible Compose interpolation, storage or proxy configuration requires explicit adaptation; the installer does not silently migrate it.
