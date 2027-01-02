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

Zero (the internal default when omitted) keeps one complete generation for blue and one for green, if both slots exist. A generation includes application, built and external infrastructure and one-off images. A positive integer retains that many additional committed generations. For example, with v4 active and v3 available for rollback, 0 retains v4 and v3, 1 also retains v2, and 2 also retains v1. Shared digests are deduplicated. A failed deployment, rollback, or secret-only reconciliation does not create an additional image generation. Historical image retention does not create extra rollback slots or preserve old deployment bundles.

```mermaid
flowchart TD
    Commit[Commit or recover release] --> Journal[Persist evicted generations and abandoned references]
    Journal --> Policy[Apply active contract retention]
    Policy --> Scope[Verify daemon binding and all project journals under the host lock]
    Scope --> Runtime[Inspect local images and all containers]
    Runtime --> Safe{Exact candidate no longer protected?}
    Safe -->|No| Retry[Keep candidate for reconciliation]
    Safe -->|Yes| Remove[Remove digest without force]
    Remove --> Confirm[Confirm absence and clear candidate]
    Remove -->|Failure| Retry
```

The journal records exact evicted release images and verified acquisitions from abandoned deployments, never images merely sharing a repository. Before Compose pulls release-managed images, the engine persists the exact references that are absent locally. It observes their presence after the pull, including partial pulls or recovery of an interrupted acquisition. A failed release cannot claim a pre-existing image or an image that was never acquired. Native Compose resolves external tags to immutable digests before pulling; those references are included in the authenticated deployment identity and the same inventory as published images. All pulls share the durable acquisition transaction and explicit missing-image policy. Every declared image must resolve locally before startup. Both application and persistent infrastructure startup disable pulling and building. A same-release retry reuses its recorded resolution, including after explicit recovery. The journal keeps at most one recovered external resolution and its verified bundle until the next deployment consumes or supersedes it; abandoned images are still eligible for cleanup. The image evidence format version and complete resolved references participate in the committed hash, including when there are no external services. Historical unversioned records are read only under their original authenticated identity. Historical adoption and retained-slot verification share the same slot contract. A new current release is required before automatic secret rotation can execute an old contract. A failed rotation of the active release does not duplicate its image resolution; retained slots referring to the same release must agree on their image evidence. Incomplete historical deployments must be recovered with their original engine before upgrading. Recovery removes the native image override and only queues observed acquisitions; it never invents historical external digests. The active contract determines retention. Older installations contribute their authenticated retained slots, not invented history. Decreasing retention can release images; increasing it does not restore previously removed images.

The managed server is bound to the local Docker daemon identity and the canonical shared Edge directory. Explicit server configuration creates the durable `bluegreen-host-scope` Docker volume containing scope labels, not application data. Existing installations must reconcile server configuration once before using this engine; deployment never creates or adopts a missing binding. Every deployment, recovery, rollback and migration verifies the binding and the existing Edge identity, then coordinates through the same directory lock used by server provisioning. The journal binds acquired references to that daemon. Another root, daemon, overridden context or unverified scope is rejected. Cleanup verifies retained and pending state from every project in that scope and protects digests and local image IDs used by any container on the daemon, including stopped containers. Do not remove the scope volume or independently manage release-image acquisition while BlueGreen is operating. Project and state roots cannot be symbolic links. Stable maintenance removes stopped or running engine-owned obsolete infrastructure containers only when neither retained slot declares their persistent service, including leftover one-off containers. It verifies Compose labels and the engine-owned bundle working directory before removing containers, then confirms removal before deleting images. Unverified ownership blocks removal; volumes and networks are not removed.

Only recorded, unreferenced digest references are removed locally, without force or ancestor pruning. Local image IDs with independently assigned tags are protected; an eligible candidate remains in the journal until that protection is removed. A failure is reported as maintenance after commit and does not undo traffic. The same committed release or `bluegreen recover` retries durable cleanup without redeploying the application. No registry, volume, container, or unrelated tag is deleted by image maintenance.

See [Deployment lifecycle](Deployment-Lifecycle) and the [operational guide](https://github.com/jmeiracorbal/docker-blue-green/blob/main/docs/README.md#7-rollback-and-operational-limits).
