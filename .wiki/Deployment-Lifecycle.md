# Deployment lifecycle

```mermaid
flowchart TD
    Release[Publish GitHub release] --> Gate{Validate contract}
    Gate -->|Reject| Stop[Stop]
    Gate -->|Accept| Build[Build application and declared infrastructure images]
    Build --> Push[Push OCI images and record digests]
    Push --> Remote{Deployment enabled?}
    Remote -->|No| Done[Publication complete]
    Remote -->|Yes| Pack[Pack immutable bundle and compute digest]
    Pack --> SSH[Verify SSH host and engine revision]
    SSH --> Receive[Receive and verify archive]
    Receive --> Preflight{Remote preflight}
    Preflight -->|Reject| Stop
    Preflight -->|Accept| Prepare[Persist intent and prepare inactive slot]
    Prepare --> Infra[Prepare shared infrastructure]
    Infra --> Pull[Pull inactive application images]
    Pull --> Before[Before-start hooks]
    Before --> Start[Start inactive application]
    Start --> Check[Verify application identity and health]
    Check --> Hooks[Before-switch hooks and recheck]
    Hooks --> Ready{Ready?}
    Ready -->|No| Keep[Keep committed traffic]
    Ready -->|Yes| Switch[Validate and reload Edge routes]
    Switch --> Commit[Commit active and previous slot identities]
    Commit --> Cleanup[Reconcile retained artifacts]
```

## Immutable transport

The reusable remote workflow runs the native bundle pack command, then transfers the archive and release manifest over SSH with strict host-key checking. The remote engine requires the exact source revision and expected bundle digest. The bundle hash includes paths, ordinary permission modes and contents.

The Go archive receiver uses a private preparation directory, rejects unsafe entries such as links, duplicate paths and path escapes, preserves ordinary permissions, and checks the resulting tree against the expected digest. It does not restore arbitrary owners or extract into an active bundle. Private credentials are not made public by permission preservation.

## Preflight and preparation

Remote preflight checks the received contract, local Docker and Compose availability, storage, required resources, declared mounts where permissions can be established and the configured secret references. Resources owned by infrastructure or Edge are distinguished from resources that must already exist. Checks do not start containers or run migrations.

A validated deployment retains its bundle under content-addressed storage. Shared infrastructure is prepared outside the slots from the validated execution plan: persistent services start, while explicitly declared one-off services run only through their lifecycle operations. The application slot runs immutable image references; lifecycle hooks run at their declared stages. Actual container identity and application health are checked before cutover. Infrastructure readiness is checked through Compose; application verification is distinct from shared infrastructure rollback.

## Commit and failure

The state journal records intent before the inactive slot is reused. Edge reload must succeed before the new active slot is committed. A failed preparation must not redirect traffic to an unverified slot. The previous rollback target is invalidated before reusing its slot.

A cleanup error after committed cutover is not evidence that traffic switched back. Read the operation result and recover the committed state when necessary.

See [Recovery and image lifecycle](Recovery-and-Image-Lifecycle).
