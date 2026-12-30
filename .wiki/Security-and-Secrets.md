# Security and secrets

## Separate trust boundaries

```mermaid
flowchart LR
    PR[Pull request validation] -->|Public config and presence only| Gate[Validation gate]
    Release[Authorized release workflow] -->|Registry write/read credentials| OCI[OCI registry]
    Release -->|Pinned SSH key and host identity| Host[Deployment host]
    Operator[Server administrator] -->|Provision and invite| Bao[OpenBao]
    Client[Developer client] -->|Scoped writer over HTTPS| Bao
    Host -->|Scoped reader proxy| Bao
    Host -->|Private runtime delivery| Containers[Declared services]
```

GitHub Actions credentials authenticate the OCI registry and SSH. They are separate from application secrets stored in OpenBao. The static validation gate checks credential presence, not credential values, and does not access the production host.

## OpenBao enrollment and delivery

The server is configured independently of projects. A one-use invitation enrolls a project writer client through native response wrapping; project runtime readers use their own scoped policy. The project contract contains the stable enrollment binding and named secret references, not reusable credentials or values.

The developer imports declared values using the CLI over trusted HTTPS. The server resolves them through its project-scoped reader proxy, creates private runtime overlays and delivers environment or read-only file references to the intended service. Shared infrastructure secret changes require explicit deployment; automatic reconciliation operates against the active application contract.

## Operational security

- Keep production dotenv files, SSH private keys, OpenBao tokens, invitation codes and recovery material out of Git.
- Verify SSH host keys independently and use the exact published engine revision.
- Restrict Docker access; membership in its administrative group is effectively root access.
- Keep OpenBao recovery material under administrator control. Managed OpenBao uses persistent single-node Raft, not a highly available cluster.
- Do not print container environments or raw secret-bearing command output. Structured diagnostics identify the failed stage and operation without exposing values.

See [Secrets lifecycle](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/secrets.md) and [Installation](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/installation.md).
