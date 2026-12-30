# Docker blue-green

[![Test CLI](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-cli.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-cli.yml) [![Deployment engine](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-engine.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-engine.yml) [![Compose validation](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/validate.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/validate.yml) [![OpenBao integration](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-openbao.yml/badge.svg?branch=main)](https://github.com/jmeiracorbal/docker-blue-green/actions/workflows/test-openbao.yml)

Blue-green deployments for Docker Compose. Publish a GitHub Release; Blue-green builds and deploys the new version, checks its health and switches traffic through Caddy.

## Architecture

```mermaid
flowchart TB
    DNS["example.net · infrastructure DNS"]
    DNS -->|"bao1.example.net"| V1
    DNS -->|"bao2.example.net"| V2
    DNS -->|"bao3.example.net"| V3

    subgraph V1["VPS 1"]
        direction TB
        E1["Caddy · Docker"]
        E1 --> B1["OpenBao · bao1.example.net"]
        E1 --> A1["app-a.example.org"]
        E1 --> A2["app-b.example.org"]
    end
    subgraph V2["VPS 2"]
        direction TB
        E2["Caddy · Docker"]
        E2 --> B2["OpenBao · bao2.example.net"]
        E2 --> A3["app-c.example.org"]
        E2 --> A4["app-d.example.org"]
    end
    subgraph V3["VPS 3"]
        direction TB
        E3["Caddy · Docker"]
        E3 --> B3["OpenBao · bao3.example.net"]
        E3 --> A5["app-e.example.org"]
    end
```

One Caddy and one managed OpenBao instance per VPS; separate project networks, secret policies and application domains. The infrastructure DNS names are independent of the applications. Each OpenBao hostname points to its own server IP. SSH can use the server IP or a dedicated DNS name.

## Deployment

```mermaid
flowchart LR
    R["GitHub Release"] --> V["Validate"] --> I["Build & push OCI images"] --> S["SSH · deploy"] --> H{"Inactive slot healthy?"}
    H -->|Yes| C["Switch Caddy traffic"]
    H -->|No| F["Keep active slot"]
```

```mermaid
flowchart TB
    U["Application domain"] --> E["Shared Caddy"]
    E -->|"Live traffic"| B["Blue · current release"]
    E -.->|"After health checks"| G["Green · next release"]
    B --> P["Persistent services · project scope"]
    G --> P
    O["OpenBao · project-scoped secrets"] --> B
    O --> G
    classDef blue fill:#dbeafe,stroke:#2563eb,color:#172554
    classDef green fill:#dcfce7,stroke:#16a34a,color:#14532d
    class B blue
    class G green
```

The previous slot is retained for rollback until it is reused. Persistent services stay outside the slots.

## Installation

Use the same [published release](https://github.com/jmeiracorbal/docker-blue-green/releases) on the server and client. Prepare DNS (TCP 80/443), SSH access and a dedicated CI Ed25519 key as described in [Getting started](docs/getting-started.md#1-deployment-server). Transfer only its public key to the server. Review the [installer](installer.sh) before running it.

### 1. Server

```bash
sudo install -d -m 700 /root/bluegreen-recovery
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/v0.1.0-beta.5/installer.sh | sudo bash -s -- --server --version v0.1.0-beta.5
```

The interactive installer configures Docker, SSH, Caddy and OpenBao. Supply the server's OpenBao hostname (e.g. `bao1.example.net`), recovery-file path (`/root/bluegreen-recovery/recovery.json`), deployment account, CI public key and ACME email. Install once per VPS.

### 2. Client

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/v0.1.0-beta.5/installer.sh | bash -s -- --client --version v0.1.0-beta.5
```

Ensure `$HOME/.local/bin` is on your PATH. From the application repository, initialize the deployment files:

```bash
bluegreen init
```

### 3. Connect and configure

On the server, generate a one-use invitation (valid for 15 minutes):

```bash
sudo bluegreen server invite app-a
```

From the application repository, enter the application hostname, registry, verified SSH destination, dotenv service and connection code:

```bash
bluegreen configure
bluegreen config check
bluegreen secrets import --env-file .env
```

The last command sends values directly to OpenBao; the versioned secrets contract contains only the stable enrollment binding and declared references. Skip the import when no application secrets are declared.

### 4. Publish

Configure these repository secrets in GitHub Actions before opening the application PR:

| Secret | Value |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | CI SSH private key |
| `OCI_REGISTRY_PULL_USERNAME` | Registry reader username |
| `OCI_REGISTRY_PULL_TOKEN` | Registry read token |

GitHub supplies `GITHUB_TOKEN` for GHCR publishing. Require the `blue-green` status check in the branch ruleset, commit the generated deployment files (never the real `.env`), merge and publish a GitHub Release. No manual deployment command is needed.

### Diagnose

```bash
bluegreen doctor
```

Reports every problem in the project contract with its fix, offline. Coding agents can learn Blue-Green with `npx skills add jmeiracorbal/docker-blue-green`. See [doctor and agent skills](docs/doctor.md).

## Supported platforms

| Server | Client |
| --- | --- |
| Ubuntu 22.04/24.04/26.04, Debian 12/13 (AMD64/ARM64, systemd) | Linux, macOS (Intel/Apple Silicon), Windows via WSL |

Ubuntu 24.04 has native server acceptance tests on AMD64 and ARM64. See [installation and platform details](docs/installation.md). The client requires Git, Bash, curl and Docker Compose v2.

## Documentation

[Project wiki](https://github.com/jmeiracorbal/docker-blue-green/wiki) — architecture, contracts, deployment and operations.

| Guide | Content |
| --- | --- |
| [Getting started](docs/getting-started.md) | DNS, keys, installation, onboarding and first release |
| [Installation](docs/installation.md) | Platforms, installer options, release binaries and source builds |
| [Deployment lifecycle](docs/README.md) ([Español](docs/README.es.md)) | Compose contract, CI, hooks, deployment, rollback and recovery |
| [Secrets lifecycle](docs/secrets.md) ([Español](docs/secrets.es.md)) | OpenBao, imports, rotation and recovery |
| [Doctor and agent skills](docs/doctor.md) | Project diagnosis checks and installable skills for coding agents |
| [Shared Edge](docs/edge.md) | Caddy, TLS routing and project network isolation |

Use a new Linux server or a controlled migration of existing services. The shared deployment account has Docker-equivalent root privileges; project networks and OpenBao policies do not isolate mutually untrusted administrators. Verify application compatibility on a real host before production.
