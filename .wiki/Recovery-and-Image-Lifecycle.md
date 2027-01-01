# Recovery and image lifecycle

## Durable transitions

```mermaid
stateDiagram-v2
    [*] --> Stable
    Stable --> Preparing: Persist deployment intent
    Preparing --> Switching: Verified inactive slot
    Switching --> Stable: Edge acknowledgement and durable commit
    Preparing --> Recovering: Failure or interruption
    Switching --> Recovering: Uncertain result
    Recovering --> Stable: Restore last committed traffic
```

Each retained application release is identified by its immutable OCI references, bundle digest, lifecycle fingerprint and, when applicable, private secret snapshot. The engine verifies retained identity before using it. A route file that happens to match the desired content does not prove that the live Caddy configuration accepted it.

The active and previous slot retain their own Compose bundles, including the version of the project contract covered by the bundle digest. Recovery and automatic secret reconciliation verify the committed release identity before interpreting a historical contract; an incoming local directory or archive cannot select historical validation. An older installation without authenticated bundles must undergo explicit migration rather than reconstructing history from the current mutable files.

## Two slots and rollback

After a successful switch the former active slot remains available for rollback until it is reused. With only two slots, preparing a third release invalidates the older rollback record before mutation. Recovery returns to the last committed traffic and removes an abandoned inactive application project; it does not delete persistent data.

Run the native operations on the authorized deployment host, from the project directory:

```bash
bluegreen recover --project myapi --env-file .env
bluegreen rollback --project myapi --env-file .env
```

Rollback is an application routing operation, not a database restore. It does not undo shared infrastructure changes, secret rotations affecting shared services, schema changes or other external effects.

## Images and cleanup

Configure extra committed image generations in the project contract:

```yaml
retention:
  images: 0
```

Zero (also the default when omitted) keeps one generation for blue and one for green, if both slots exist. A positive integer retains that many additional committed generations. For example, with v4 active and v3 available for rollback, 0 retains v4 and v3, 1 also retains v2, and 2 also retains v1. Shared digests are deduplicated. A failed deployment, rollback, or secret-only reconciliation does not create an additional image generation. Historical image retention does not create extra rollback slots or preserve old deployment bundles.

```mermaid
flowchart TD
    Commit[Commit or recover release] --> Journal[Persist evicted generations and abandoned references]
    Journal --> Policy[Apply active contract retention]
    Policy --> Scope[Verify all project journals under managed server lock]
    Scope --> Runtime[Inspect local images and all containers]
    Runtime --> Safe{Exact candidate no longer protected?}
    Safe -->|No| Retry[Keep candidate for reconciliation]
    Safe -->|Yes| Remove[Remove digest without force]
    Remove --> Confirm[Confirm absence and clear candidate]
    Remove -->|Failure| Retry
```

The journal records exact evicted release images and abandoned deployment references, never images merely sharing a repository. The active contract determines retention. Older installations contribute their authenticated retained slots, not invented history. Decreasing retention can release images; increasing it does not restore previously removed images.

All projects in the managed server's shared Edge directory participate in one directory lock, also used by server provisioning. Cleanup verifies retained and pending state from every project in that scope and protects digests and local image IDs used by any container on the Docker daemon, including stopped containers. BlueGreen's managed server model uses one shared Edge and deployment account; independent installations sharing a daemon are not a supported coordination scope.

Only recorded, unreferenced digest references are removed locally, without force or ancestor pruning. A failure is reported as maintenance after commit and does not undo traffic. The same committed release or `bluegreen recover` retries durable cleanup without redeploying the application. No registry, volume, container, or unrelated tag is deleted by image maintenance.

See [Deployment lifecycle](Deployment-Lifecycle) and the [operational guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/README.md#7-rollback-and-operational-limits).
