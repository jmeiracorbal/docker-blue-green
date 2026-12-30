# Architecture

## Component boundaries

```mermaid
flowchart TB
    Dev[Developer workstation] -->|init, configure, check| Contract[Project repository]
    Contract --> Actions[GitHub Actions]
    Actions -->|Build and publish| OCI[OCI registry]
    Actions -->|Verified SSH| Engine[Go deployment engine]
    OCI -->|Digest-pinned images| Engine
    Engine --> Docker[Docker Engine and Compose]
    Engine --> State[Durable project state and bundles]
    Engine --> Edge[Shared Caddy]
    Engine -->|Scoped reader proxy| Bao[OpenBao]
    Docker --> App[Blue and Green application slots]
    Docker --> Infra[Shared project infrastructure]
    Edge --> App
    App --> Infra
```

The client initializes and validates the declarative project configuration. GitHub Actions performs validation, image publication and optional release deployment. The same pinned engine revision runs on the client, CI and deployment server. Docker Compose executes the containers; the native engine owns deployment ordering, immutable state, secret delivery and routing.

## Multiple projects and hosts

```mermaid
flowchart TB
    DNS[Public DNS]
    DNS --> H1
    DNS --> H2
    subgraph H1[Linux host A]
        direction TB
        C1[Shared Caddy]
        B1[Managed OpenBao]
        P1[Project A]
        P2[Project B]
        C1 --> P1
        C1 --> P2
        C1 --> B1
    end
    subgraph H2[Linux host B]
        direction TB
        C2[Shared Caddy]
        B2[Managed OpenBao]
        P3[Project C]
        C2 --> P3
        C2 --> B2
    end
```

A host has one managed Edge. Managed OpenBao is normally provisioned per host; an explicitly selected external HTTPS backend is also supported. Each project's ingress network is separate; Caddy joins the required networks. Blue and Green have private slot networks and share only explicitly declared project infrastructure. Secrets use project-scoped policies and reader identities.

```mermaid
flowchart TB
    User[Public application hostname] --> Caddy[Shared Edge]
    Caddy -->|Live traffic| Blue[Blue slot]
    Caddy -.->|After successful cutover| Green[Green slot]
    Blue --> Infra[Persistent project services]
    Green --> Infra
    Secrets[Project-scoped OpenBao] --> Blue
    Secrets --> Green
    classDef blue fill:#dbeafe,stroke:#2563eb,color:#172554
    classDef green fill:#dcfce7,stroke:#16a34a,color:#14532d
    class Blue blue
    class Green green
```

The active color alternates; neither color is permanently the production slot. Shared infrastructure and external side effects are outside application rollback.

See [Shared Edge](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/edge.md) and [Security and secrets](Security-and-Secrets).
