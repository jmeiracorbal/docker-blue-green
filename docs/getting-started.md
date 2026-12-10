# Getting started with Blue-Green

[Main README](../README.md) · [Deployment lifecycle](README.md) · [Secrets lifecycle](secrets.md) · [Shared Edge](edge.md)

The normal flow is local repository preparation, GitHub validation, server provisioning, optional secret import and an application release. Use the same published Blue-Green revision on the client and server. Check [supported platforms](../README.md#supported-platforms); macOS and WSL are client-only.

## 1. Developer workstation

Install as your normal user. Git, Bash, curl and Docker Compose v2 are required for an existing Compose project. Go is not required. Add `$HOME/.local/bin` to PATH.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | bash -s -- --client
cd miapi
bluegreen init
bluegreen configure
```

Classify versioned application services and shared infrastructure (for example PostgreSQL and Redis). Configure the project identifier, ingress, OCI registry and SSH destination. Verify the SSH host key independently. Review generated Compose files, shared networks, persistent volumes, healthchecks and lifecycle operations. Initialization does not start containers or change the original source Compose.

If a selected dotenv file contains application credentials, declare its names and the planned OpenBao HTTPS address before the first PR. For example, for the API service:

```bash
bluegreen configure --openbao-url https://bao.example.com --env-file .env --env-service api
```

Repeat the declaration for each service with its appropriate fields, including shared infrastructure. Use a selected file containing only the intended fields; a names-only template works for declarations when no local env_file is being replaced. The generated Compose is updated to use the declared delivery, including explicitly mapped environment aliases. No values are serialized. If the original Compose uses an env_file, select that actual file to remove its deployment dependency. The address and references remain in `deploy/bluegreen.yml`. The chosen hostname must match the server installation.

```bash
bluegreen config check
git add deploy/ .github/ .env.example
git commit -m "Configure Blue-Green deployment"
git push
```

Open a PR. Never add production dotenv files, writer credentials or private keys to Git. Keep the synthetic CI environment free of real values. The initializer pins generated workflows to the installed engine revision.

## 2. GitHub

In the application repository, configure these Actions secrets:

| Name | Purpose |
| --- | --- |
| SERVER_SSH_PRIVATE_KEY | Private key for the deployment account |
| OCI_REGISTRY_PULL_USERNAME | Registry reader account |
| OCI_REGISTRY_PULL_TOKEN | Registry read token |

GitHub provides GITHUB_TOKEN automatically for image publication. Require the `blue-green` status check in the branch ruleset and merge the validated PR into the main branch.

## 3. Deployment server

Point the application domains and, for managed OpenBao, its planned domain to the host. Ports 80/443 must be available to Edge; migrate an existing proxy explicitly. The CI runner needs access to SSH. Use a supported Linux server with systemd and the matching engine release.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | sudo bash -s -- --server
```

The installer prepares Docker, SSH, the dedicated deployment account, shared Edge and OpenBao. Enter the project identifier, CI SSH public key file, ACME email and select managed OpenBao (default) or external OpenBao. Use the same HTTPS domain declared locally. For managed mode provide a protected administrator recovery destination; for external mode provide the HTTPS origin and an authorized administrator token file. The installer generates a project writer credential outside its managed directories. Transfer only that writer file securely to the developer, not the recovery bundle or reader identity.

The server's project-local .env is created by the installer for Edge. The workflow never uploads or overwrites it. Only explicitly required non-secret Compose interpolation settings belong there; application dotenv values declared in OpenBao do not require manual copying to that file. Keep Docker access restricted: it is root-equivalent.

## 4. Developer workstation — seed values

Once the server is ready and the PR is merged, keep the supplied writer credential in a private directory outside the repository, owned by your account with mode 0600. From the repository root:

```bash
BAO_WRITER_FILE="$HOME/.config/bluegreen/miapi-writer.json" bluegreen secrets import --env-file .env
```

The importer uses the stored HTTPS origin, authenticates with the project AppRole, confirms field names, writes the declared values and revokes its temporary token. It does not update YAML or require a second PR. A private CA requires an explicitly trusted CA file (`BAO_CACERT`). A project without application secret references skips this import.

## 5. Publish the release

Publish a GitHub Release from the merged main commit. The generated workflow validates the contract, builds and publishes immutable OCI images and invokes Blue-Green on the server through SSH. The engine resolves all declared secrets, prepares shared infrastructure, starts the inactive slot and switches Edge only when the application is healthy.

Each subsequent application release follows the same GitHub workflow. No manual deployment command is required. The previous application slot and its secret snapshot remain available for rollback until that slot is reused.

## Operations on the deployment server

As the deployment user:

```bash
cd ~/.local/share/docker-blue-green/miapi
bluegreen rollback --project miapi --env-file .env
bluegreen recover --project miapi --env-file .env
```

Rollback does not revert database schema, data, shared infrastructure credentials or external side effects. Keep database changes compatible with both slots. Recovery resolves interrupted application transactions. For managed OpenBao after a restart, the administrator runs `sudo bluegreen server openbao unseal --recovery-file FILE` with protected recovery material. See the [secrets lifecycle](secrets.md) for credential custody, delivery and rotation. An existing application with incompatible Compose interpolation, storage or proxy configuration requires explicit adaptation; the installer does not silently migrate it.
