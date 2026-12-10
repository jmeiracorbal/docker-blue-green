# Getting started with Blue-Green

[Main README](../README.md) · [Deployment lifecycle](README.md) · [Secrets lifecycle](secrets.md) · [Shared Edge](edge.md)

Suppose a user has an application called `miapi`, uses Docker Compose, hosts the source code on GitHub, and wants to deploy it automatically to a Docker server using Blue-Green.

This guide follows the complete user experience, distinguishing the actions the user performs from the operations Blue-Green automates. It assumes an existing GitHub repository, a Linux deployment host, an OCI registry account, Docker Engine with Compose v2, and Go 1.23 or later on the development machine. Hostnames, account names and email addresses below are examples; replace them with your own.

The server contract requires Linux AMD64 or ARM64, local Docker Engine, Docker Compose v2 and systemd. Check the [supported platform matrix](../README.md#supported-platforms) before provisioning the host. The [one-line installer](../README.md#installation) requires an explicit `--client` or `--server` mode and selects the latest stable release by default, the latest published prerelease with `--canary`, or an exact tag with `--version TAG`. macOS and WSL are supported in client mode only.

## Onboarding contract

The supported user journey must keep the following responsibilities separate. The repository is finalized before secret values are seeded. This is the contract for the managed OpenBao draft, not a claim that every stage is already released.

1. **Developer workstation, repository root:** install the client, run `bluegreen init`, `bluegreen configure` and `bluegreen config check`. Declare required dotenv field names and the planned OpenBao HTTPS origin in `deploy/bluegreen.yml` without any values. Commit, push and open a PR.
2. **GitHub:** configure the required Actions repository secrets and merge the validated PR into the main branch.
3. **Deployment server:** run the server installer. Choose managed OpenBao (default) or an explicitly configured external HTTPS origin. Prepare Docker, SSH, Edge and project-scoped secret identities. The developer's local configuration does not provision this host.
4. **Developer workstation, repository root:** if the application has a dotenv, run `bluegreen secrets import --env-file .env`. Use the previously declared HTTPS origin, never SSH; seed values into the declared paths without changing tracked files. Authentication material remains outside Git. This step requires a reachable, trusted HTTPS endpoint.
5. **GitHub:** publish an application release from the merged main commit. The generated workflow builds and publishes the OCI images and deploys through Blue-Green.

Managed external HTTPS ingress and automatic container environment delivery remain unfinished in the draft; the existing deployment contract delivers secret files. The final acceptance test must exercise the complete sequence, including applications and persistent infrastructure.

## 1. Start with an existing project

The user starts with their usual project:

```text
miapi/
├── src/
├── Dockerfile
├── compose.yml
└── README.md
```

Its Compose definition contains two services:

- `api`: the versioned application, updated with each release.
- `postgres`: persistent infrastructure that must not be duplicated between slots.

The API listens on container port 8080 and has an application-specific Docker healthcheck. The existing Compose must explicitly connect the API and PostgreSQL through a shared application-to-infrastructure network. Blue-Green preserves the declared shared network and keeps PostgreSQL separate from public Edge ingress. It does not invent the API's healthcheck, provision database credentials, or migrate an existing database or volume.

## 2. Initialize Blue-Green

Install the client from the same published engine release as the server. On Linux, macOS or WSL, run as your normal user, without sudo. Ensure `$HOME/.local/bin` is on your shell PATH. Use `--canary` for prereleases (requires jq) or `--version TAG` for an exact release. No Go compiler or server provisioning is required.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | bash -s -- --client
```

From the root of the application repository, run:

```bash
bluegreen init
```

The CLI discovers the Compose services and asks the user to classify them. For this example, the interaction is:

```text
Service api: [a]pplication or [i]nfrastructure? a
Service postgres: [a]pplication or [i]nfrastructure? i
```

Blue-Green generates the required project structure automatically:

```text
miapi/
├── src/
├── Dockerfile
├── compose.yml
├── deploy/                         [generated]
│   ├── bluegreen.yml
│   ├── compose.yml
│   └── infrastructure/
│       └── compose.yml
├── .github/                        [generated files below]
│   ├── workflows/
│   │   ├── blue-green.yml
│   │   └── release.yml
│   └── blue-green.env
├── .env.example                    [generated]
└── README.md
```

The user does not have to write the workflows or split the services into separate Compose files manually. The source Compose and application code are not rewritten. Check that the generated application and infrastructure definitions preserve the intended database connectivity and that the application has a valid healthcheck. Initialization does not start containers.

## 3. Configure the project

Run the interactive configuration command:

```bash
bluegreen configure
```

The CLI asks for the required information. On a freshly initialized project, an example interaction is:

```text
Project identifier: miapi
Public hostname: api.example.com
Application service: api
Container TCP port: 8080
OCI registry host: ghcr.io
OCI image repository: empresa/miapi
OCI registry username: empresa
Enable SSH deployment? (yes/no): yes
SSH deployment host: server.example.com
SSH deployment user: deploy
SSH deployment port: 22
Verified SSH known_hosts line: <independently verified public host key entry>
```

The host key entry must be obtained from a trusted source and verified independently. The final prompt expects an actual OpenSSH `known_hosts` line, not the illustrative text above. Never enter the private SSH key into the declarative contract.

The information is saved in the project's declarative configuration. The user does not have to enter it again for every deployment. `deploy/bluegreen.yml` owns the project identifier, registry and optional SSH destination; `deploy/compose.yml` is the sole source of public routes through `x-bluegreen.ingress`.

Validate the generated configuration before committing it:

```bash
bluegreen config check
bluegreen secrets plan
```

**Engine revision:** `bluegreen init` and `bluegreen configure` pin all managed workflow callers, `engine_ref` inputs and `ENGINE_REF` values to the revision embedded in the CLI. There is no manual YAML alignment. Use the same release revision on the developer machine and deployment host. Before transferring the deployment bundle, the SSH workflow rejects a missing or mismatched host-wide executable. It never uploads a separate per-project binary.

## 4. Initial server and GitHub configuration

On supported Linux hosts, [the server installer](../README.md#linux-server-installer) automates Docker/Compose and OpenSSH bootstrap, verified CLI installation, deployment-account provisioning and project environment preparation. It requires a published engine release with the installer-compatible binary assets. The table below describes the responsibilities for manual preparation and the deployment engine; DNS, application-specific configuration, GitHub secrets and branch protection remain the user's responsibility.

| Configuration | Responsibility |
| --- | --- |
| Install Docker Engine and Compose v2 on the server | User |
| Configure SSH access | User |
| Configure DNS | User |
| Prepare the server-local `.env` | User |
| Configure the three GitHub repository secrets | User |
| Make the `blue-green` check mandatory | User |
| Install and configure shared Caddy | Blue-Green |
| Manage Blue and Green slots | Blue-Green |
| Generate and update routes | Blue-Green |
| Build, publish and deploy OCI images | Blue-Green workflows |

Create or provision the authorized SSH account (`deploy` in this example) with permission to execute Docker commands. The GitHub Actions runner must be able to reach the server's SSH port. Docker daemon access is effectively root access, so restrict the deployment account and its credentials appropriately. Configure `api.example.com` to resolve to the server and make ports 80/443 available for shared Caddy and certificate issuance.

### Prepare the server environment

The remote deployment workflow uses the SSH account's project directory `~/.local/share/docker-blue-green/miapi`. Prepare this directory as the deployment account before the first release:

```bash
install -d -m 700 ~/.local/share/docker-blue-green/miapi
cd ~/.local/share/docker-blue-green/miapi
```

Create a protected `.env` file there (mode 600). For example, the non-sensitive Edge configuration is:

```dotenv
DEPLOY_NETWORK=bluegreen
CADDY_IMAGE=caddy:2.10-alpine
CADDY_ACME_EMAIL=admin@example.com
HTTP_PORT=80
HTTPS_PORT=443
```

Complete the non-secret application-specific variables from the generated `.env.example`. The five Edge settings must be identical across all projects on the same host. The remote workflow does not upload or overwrite this file. Application credentials are handled separately; see the [secrets lifecycle](secrets.md) for optional OpenBao integration and the trusted-host workflow.

### Configure GitHub

Under **Settings → Secrets and variables → Actions** in the application repository, add these repository secrets:

| Name | Value |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | Private key authorized for the deployment SSH account |
| `OCI_REGISTRY_PULL_USERNAME` | OCI registry reader account |
| `OCI_REGISTRY_PULL_TOKEN` | Registry token with read permission |

All three are currently required when remote deployment is enabled. GitHub provides `GITHUB_TOKEN` automatically for GHCR image publication. Do not commit credentials to Git or copy production values into `.github/blue-green.env`.

Under **Settings → Rules → Rulesets**, configure `blue-green` as a required status check for the protected branch. The generated workflow alone does not activate branch protection.

## 5. Publish the first version

From this point, the user works normally with GitHub: commit the generated deployment configuration, open a pull request, pass validation, merge, and publish a GitHub Release `v1.0.0` from the merged application commit.

```mermaid
flowchart TD
    A["GitHub Release v1.0.0"] --> B["Validate the contract"]
    B --> C["Build OCI images"]
    C --> D["Publish images to the registry"]
    D --> E["Transfer the deployment bundle via SSH"]
    E --> F["Deploy to the Blue slot"]
    classDef blue fill:#dbeafe,stroke:#2563eb,color:#1e3a8a
    class F blue
```

The user **does not need to run `bluegreen deploy`**. GitHub Actions takes care of it, including generating `release.json` with the immutable image digests, transferring the deployment bundle and invoking the matching host-wide engine at `/usr/local/bin/bluegreen`.

Validation, publication or deployment failures stop the corresponding operation. A pull request passing validation does not prove that the production containers are healthy; the engine checks the actual slot before switching traffic.

## 6. Publish a second version

The user publishes `v1.1.0` in the same way. Blue-Green prepares the inactive Green slot while Blue continues serving the API. Once the new containers are ready and healthy, the engine switches traffic through shared Caddy.

```mermaid
flowchart TD
    U["API consumer"] --> E["Caddy / Edge"]
    E -.-> B["BLUE<br/>API v1.0.0<br/>Available for rollback"]
    E ==>|Active traffic| G["GREEN<br/>API v1.1.0<br/>Active"]
    B --> P[("Shared PostgreSQL")]
    G --> P
    classDef blue fill:#dbeafe,stroke:#2563eb,color:#1e3a8a
    classDef green fill:#dcfce7,stroke:#16a34a,color:#14532d
    class B blue
    class G green
```

The dotted link represents the retained rollback target, not live traffic. PostgreSQL is shared persistent infrastructure and is not duplicated as part of the Blue/Green application slots. The previous application release remains available until its slot is reused. Database schema changes must remain compatible with both application versions; an application rollback does not revert database data or migrations.

## 7. Rollback and recovery

This is where the current interface is less convenient. To return to the previous release, the user connects to the server as the authorized deployment account, enters the project directory and runs:

```bash
cd ~/.local/share/docker-blue-green/miapi
bluegreen rollback --project miapi --env-file .env
```

If an operation is interrupted and independent recovery is needed, run the following command using an engine revision that supports transactional recovery:

```bash
bluegreen recover --project miapi --env-file .env
```

The `--dir .` argument can be omitted because the working directory is the default. `--project` is still required, and `--env-file .env` explicitly supplies the server-local environment. Both commands operate on the deployment host, not the developer's repository. Recovery also runs automatically before a new deployment or rollback when a pending transaction exists; independent `recover` is useful when the outcome of an earlier operation is uncertain. It does not reverse a successfully committed rollback.

## User experience at a glance

| Operation | Required interaction |
| --- | --- |
| Initialize | `bluegreen init` |
| Configure | `bluegreen configure` |
| Validate locally | `bluegreen config check` |
| Deploy | Publish a GitHub Release |
| Update | Publish another GitHub Release |
| Rollback | Manual command on the deployment host |
| Independent recovery | Manual command on the deployment host |

**Most of the remaining user effort is in the initial provisioning and administrative operations.** Routine publication and deployment are already automated. A future improvement is to simplify administrative CLI commands so the project and its environment are resolved from the established deployment context:

```bash
bluegreen init
bluegreen configure
bluegreen rollback
bluegreen recover
```

The last two commands in this final example represent the intended future user experience, not currently supported argument-free invocations. The server installer automates initial host preparation on supported systems; it requires a published release containing its binary assets. The simplified argument-free administration commands are still future improvements.

For the complete technical contract, immutable release bundles, runner configuration, migration of legacy deployments, transaction recovery and operational limits, refer to the [project integration and deployment lifecycle](README.md).
