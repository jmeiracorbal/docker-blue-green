# Blue-Green
Blue-Green is a native Go deployment engine for Docker Compose projects. A GitHub release publishes immutable OCI images and can deploy them through verified SSH to a Linux host. The engine starts the inactive slot, checks it, and switches traffic through a shared Caddy instance.

```mermaid
flowchart LR
    Repo[Application repository] --> CI[Validation and release workflows]
    CI --> Registry[OCI registry]
    CI -->|Verified SSH and bundle| Host[Blue-Green server]
    Registry --> Host
    Host --> Edge[Shared Caddy]
    Edge --> Slot[Active application slot]
```

## Documentation

- [Architecture](Architecture): components, network boundaries and multi-project hosting.
- [Project contract](Project-Contract): native integration, Compose, images and lifecycle.
- [Deployment lifecycle](Deployment-Lifecycle): publication, immutable bundles, preflight and cutover.
- [Recovery and image lifecycle](Recovery-and-Image-Lifecycle): rollback, durable state and maintenance.
- [Security and secrets](Security-and-Secrets): SSH, OpenBao and trust boundaries.
- [Operations](Operations): installation, onboarding, diagnosis and upgrades.

The wiki describes the released implementation. See the [repository](https://github.com/jmeiracorbal/docker-blue-green), [releases](https://github.com/jmeiracorbal/docker-blue-green/releases) and [getting started guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/getting-started.md) for executable instructions and supported platforms.
