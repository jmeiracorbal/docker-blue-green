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
    Prepare --> InfraPull[Acquire all infrastructure images by immutable digest]
    InfraPull --> Infra[Start persistent infrastructure without pulling]
    Infra --> VerifyInfra[Verify persistent infrastructure identity and health]
    VerifyInfra --> Pull[Pull inactive application images]
    Pull --> Before[Before-start hooks]
    Before --> VerifyAfter[Recheck persistent infrastructure]
    VerifyAfter --> Start[Start inactive application]
    Start --> Check[Verify application and persistent infrastructure]
    Check --> Hooks[Before-switch hooks and final identity checks]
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

A validated deployment retains its bundle under content-addressed storage. Shared infrastructure is prepared outside the slots from the validated execution plan. Native Compose resolves external image tags to immutable OCI digests before acquisition; these references are bound to the committed release and bundle identity. The pending journal owns a native Compose image override that pins the external references without editing the source bundle. All application, persistent infrastructure and one-off images use the same durable pull transaction and `missing` policy. Persistent services then start with `--no-build --pull never`, while explicitly declared one-off services run only through their lifecycle operations. Failed resolution or acquisition aborts startup; no implicit pull is attempted. Commit and recovery remove the execution override. A recovered external resolution remains bound to its exact release and bundle until consumed or superseded. Current image evidence is explicitly versioned and requires every external service, even when the recorded map is empty. The effective application model is verified before invalidating its rollback target. Every actual deployment recreates the inactive application containers, even when the image is unchanged, so their mounts use the selected secret snapshot. An exact unchanged release does not recreate containers. Lifecycle hooks run at their declared stages. The engine verifies the effective Compose project and immutable image references of all project infrastructure before startup. After startup, the same runtime verifier used for application slots checks the local image ID, Compose project and service labels, running state and health of persistent infrastructure. A declared probe must be healthy; infrastructure without one may have no health status, but an unhealthy or indeterminate state is rejected. Checks precede dependent lifecycle operations and are repeated after hooks and before cutover. Before each hook, the resolved Compose image reference must match the release and resolve to a local immutable image ID. The hook runs synchronously with pulling disabled and is automatically removed; success requires exit zero and an unchanged local image identity. Rollback and secret-only automatic reconciliation do not apply historical image expectations to shared infrastructure.

## Commit and failure

The state journal records intent before the inactive slot is reused. Edge reload must succeed before the new active slot is committed. A failed preparation must not redirect traffic to an unverified slot. The previous rollback target is invalidated before reusing its slot. One verified maintenance operation retires engine-owned obsolete infrastructure before one-off execution and after commit, protecting persistent services in both retained slot plans and in any incoming plan being prepared. Reclassification from persistent to one-off is rejected while a retained slot requires that service. Image retention never deletes volumes.

A cleanup error after committed cutover is not evidence that traffic switched back. Read the operation result and recover the committed state when necessary.

See [Recovery and image lifecycle](Recovery-and-Image-Lifecycle).
