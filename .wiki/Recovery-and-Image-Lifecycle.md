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

The current engine preserves the active and previous release image references and attempts to remove older digests from their repositories after a successful committed switch. This is local Docker image maintenance, not deletion from the OCI registry. A cleanup error is reported after commit; the release remains committed.

The current policy is fixed. It is not a configurable historical retention policy and must not be interpreted as a server-wide ownership guarantee for repositories shared across projects. Recovery and same-release retries should be evaluated separately from image cleanup. Never use global forced Docker pruning as a substitute for verified retention.

See [Deployment lifecycle](Deployment-Lifecycle) and the [operational guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/README.md#7-rollback-and-operational-limits).
