# Secrets lifecycle

The server installer selects managed OpenBao by default, or an external instance with `--external-openbao HTTPS_ORIGIN`. Managed OpenBao uses persistent Raft storage and local TLS. The installer initializes and unseals the managed instance with an explicitly designated administrator recovery file (`--recovery-file FILE`), creates scoped reader and writer AppRoles, and installs the project proxy. External enrollment uses `--admin-token-file FILE`. The recovery file must remain under administrator custody outside managed directories; redistribute the Shamir shares to independent offline custodians. After a restart, run `sudo bluegreen server openbao unseal --recovery-file FILE` on the deployment server. SSH import and automatic environment delivery remain pending. The manual setup sections below describe independently provisioned credentials, not the normal managed installer flow.

[Main README](../README.md) · [Deployment lifecycle](README.md) · **English** · [Español](secrets.es.md)

The implemented secrets lifecycle has **two independent concerns**: GitHub Actions repository secrets authenticate CI/CD access to SSH and OCI; optional OpenBao KV v2 references provide application credentials at runtime. OpenBao is **not required** to initialize, validate, publish or deploy an application. It becomes active only when the project declares secret references in `deploy/bluegreen.yml`.

## Who does what?

| Activity | Developer | GitHub Actions | Server / OpenBao administrator |
| --- | --- | --- | --- |
| Integrate the application | `bluegreen init`, `bluegreen configure` | Validates generated contract | Prepares Docker host independently |
| Add application credentials | Uses `bluegreen secrets import` or declares `secrets add` references | Validates references without values | Creates scoped identities and policies; may provision KV manually |
| Configure OpenBao | No host credentials required | Never configures the proxy | Runs `sudo bluegreen secrets setup` |
| Check readiness | `bluegreen secrets plan` | Checks configured GitHub repository secret presence | Runs `bluegreen secrets check` against the project proxy |
| Consume credentials | Reads `/run/secrets/<name>` in the application | Never receives OpenBao values | Engine resolves values and mounts read-only files |
| Rotate / roll back | Does not manually copy values | Does not rotate KV | Updates KV; host reconciliation handles versions |

Only execute the commands relevant to your project. In particular, `list` and `fields` are optional discovery operations.

## 1. Start without OpenBao

In an existing application repository:

```bash
bluegreen init
bluegreen configure
bluegreen config check
bluegreen secrets plan
```

An example `deploy/bluegreen.yml` contains **no `openbao:` section**:

```yaml
version: 1
project: myapi
registry:
  host: ghcr.io
  repository: company/myapi
  username: company
```

No proxy connection or OpenBao secret snapshot is attempted. The generated `blue-green` workflow still validates the application contract. If SSH deployment is configured, the required **GitHub** secrets are checked independently. A project using another credential mechanism must arrange its delivery explicitly; the engine does not silently substitute a different secrets backend.

## 2. Developer: opt in with a reference

Suppose service `api` needs a provider API key. From the developer workstation, after the project has been initialized and configured:

```bash
bluegreen secrets add \
  --dir . \
  --project myapi \
  --mount kv \
  --service api \
  --name provider_api_key \
  --path integrations/provider \
  --field api_key
```

Providing both `--path` and `--field` makes this operation **offline**: it does not require the server-side proxy. The CLI appends **references, never secret values**:

```yaml
openbao:
  mount: kv
  secrets:
    - service: api
      name: provider_api_key
      path: integrations/provider
      field: api_key
```

For this project the actual KV v2 API path is `kv/data/projects/myapi/integrations/provider`. The project prefix is automatically applied by the CLI, so do **not** include `projects/myapi` in `--path`.

Check and commit the declaration:

```bash
bluegreen config check
bluegreen secrets plan
```

The pull-request workflow verifies the service target and reference structure. It **does not** access the real OpenBao value or prove that the provider accepts it.

### Importing an explicitly selected .env file

The developer can import an existing dotenv file **from the local workstation** and register all its references in a single operation:

```bash
bluegreen secrets import --env-file .env --service api --mount kv
```

`--dir` selects the project root (default `.`). The command reads only the indicated regular file, validates every assignment, prints the field **names** and destination, then requires an explicit `yes` confirmation before connecting to OpenBao. All entries are imported; prepare a separate, limited dotenv file when only some variables belong in OpenBao. The original file is not modified.

The developer needs an **HTTPS** OpenBao endpoint (`BAO_ADDR`) and a locally authenticated **write-scoped** session. The importer accepts the standard `BAO_TOKEN`, `BAO_TOKEN_PATH` or default `~/.vault-token` login session, plus `BAO_CACERT` for a private CA. Never place a token in CLI flags or the repository. The developer identity needs `read`, `create` and, for authorized updates, `update` capabilities on the project's KV v2 data path; the server-side AppRole retains **read-only** permissions.

For project `myapi` and service `api`, all fields are stored in the **single** KV v2 object `kv/data/projects/myapi/env/api`. The `DATABASE_PASSWORD` field is referenced as `service: api`, `name: database_password`, `path: env/api`, `field: DATABASE_PASSWORD`, producing the container file `/run/secrets/database_password`. All names are normalized and checked for collisions before any write. Existing unrelated KV fields are preserved.

Identical repeated imports create **no new KV version**. Changes to existing fields fail unless the developer explicitly adds `--update`; every write uses KV v2 CAS to reject concurrent modifications. If KV succeeds but the local YAML cannot be saved, the command reports the partial failure; repeating the same import reconciles the references without another KV version. The import does **not** install OpenBao, populate CI secrets, create environment variables inside containers, or read `.env` automatically during `init`.

### Manual provisioning of existing .env variables

Manual provisioning remains supported when local import is not appropriate. `bluegreen secrets add` creates a reference, not a KV value; `bluegreen secrets plan` reports requirements only, and `bluegreen secrets setup` installs the deployment proxy.


Given an existing application's `.env`:

```dotenv
DATABASE_HOST=postgres
DATABASE_PORT=5432
DATABASE_PASSWORD=[redacted]
JWT_SECRET=[redacted]
```

Manual migration proceeds as follows:

1. **Developer:** identify which values are sensitive. Non-sensitive settings needed for Compose interpolation stay in the server-local `.env`.
2. **OpenBao administrator:** manually provision the *real* values in an authorized OpenBao KV v2 interface, CLI or API: `projects/myapi/database` with field `password` and `projects/myapi/authentication` with field `jwt_secret`. The administrator needs OpenBao permissions; `docker-blue-green` does not populate these entries.
3. **Developer:** declare the existing values as references in the project repository:

   ```bash
   bluegreen secrets add --project myapi --mount kv --service api \
     --name database_password --path database --field password
   bluegreen secrets add --project myapi --service api \
     --name jwt_secret --path authentication --field jwt_secret
   bluegreen secrets plan
   ```

4. **Server administrator:** with the OpenBao proxy installed and the project contract present on the host, execute `bluegreen secrets check --dir . --project myapi`. This checks access to the real values without printing them.
5. **Application developer:** read `/run/secrets/database_password` and `/run/secrets/jwt_secret` at runtime. **The engine does not automatically set the environment variables `DATABASE_PASSWORD` or `JWT_SECRET`.** Applications that currently read environment variables must explicitly support reading secret files.

After verifying a successful deployment using the mounted files, remove plaintext secrets from deployed `.env` files and other copies through a controlled credential-management procedure. Do not remove them before the application has been adapted and verified. The server-local `.env` is still used for non-secret Compose settings.

Neither `secrets add` nor `secrets import` injects environment variables into containers. Importing is an explicit opt-in operation.

### Optional interactive discovery on the host

Once the proxy is configured and the project contract is available on the **deployment host**, use:

```bash
bluegreen secrets list --dir . --project myapi --mount kv
bluegreen secrets fields --dir . --project myapi --mount kv --path integrations/provider
```

These commands reveal authorized paths and field **names**, not values. Running `bluegreen secrets add` without `--path` and `--field` at that host also provides a guided selection. These operations are unnecessary when the developer already knows the reference.

## 3. Administrator: provision the real secret and project proxy

This is **not a developer workstation or pull-request job**. Before running the setup command, the server administrator must:

1. Provide an existing **HTTPS OpenBao server** with KV v2 mount `kv` and store the `api_key` field at `projects/myapi/integrations/provider`.
2. Create a project-scoped AppRole with a policy permitting only the required KV paths. For example:

   ```hcl
   path "kv/data/projects/myapi/*" {
     capabilities = ["read"]
   }
   path "kv/metadata/projects/myapi" {
     capabilities = ["list"]
   }
   path "kv/metadata/projects/myapi/*" {
     capabilities = ["list"]
   }
   ```

3. Prepare protected **regular files** containing RoleID and SecretID on the Linux deployment host, and ensure the deployment user, systemd and the `bao` binary with proxy support exist.

On the deployment server:

```bash
sudo bluegreen secrets setup --project myapi
```

The CLI prompts for the HTTPS OpenBao **origin URL**, Linux deployment account and **paths** to the existing RoleID/SecretID files. It does **not** prompt for or print their values. Setup installs one isolated systemd-managed proxy and reconciliation timer for the project; its socket is `/run/bluegreen/myapi/openbao.sock`. It does not create the OpenBao server, KV values, AppRole or policy.

When the project's deployment contract is available in the server working directory:

```bash
bluegreen secrets check --dir . --project myapi
```

This validates access to **real** referenced values through the project socket without printing them. A missing value, denied policy, unavailable proxy or invalid reference causes failure.

## 4. GitHub secrets are different from OpenBao secrets

If the project enables **remote SSH deployment**, the generated `repository-secrets` job requires these GitHub Actions repository secrets under *Settings → Secrets and variables → Actions*:

| Secret | Purpose |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | SSH authentication for deployment |
| `OCI_REGISTRY_PULL_USERNAME` | OCI registry reader identity |
| `OCI_REGISTRY_PULL_TOKEN` | OCI registry read token |

GitHub supplies `GITHUB_TOKEN` automatically for GHCR publication; it is not a manually provisioned repository secret. When remote deployment is disabled, the generated gate does not require the three SSH/OCI secrets.

GitHub evaluates **presence-only Boolean expressions**, never exposing secret values to the validation runner. It cannot establish credential correctness, access to the deployment server or availability of OpenBao KV values. To prevent merging, the project repository must configure the `blue-green` check as required in GitHub branch rules.

## 5. What happens during deployment?

```mermaid
flowchart TD
    A[Developer declares references] --> B[PR validates declarations]
    B --> C[Release validation and OCI publication]
    D[Administrator provisions KV and AppRole] --> E[Project proxy available on host]
    C --> F[Authorized deployment begins]
    E --> F
    F --> G{OpenBao references?}
    G -->|No| H[No OpenBao lookup]
    G -->|Yes| I[Resolve all required KV values]
    I -->|Missing| X[Fail before traffic cutover]
    I -->|Resolved| J[Write private versioned snapshot]
    J --> K[Mount read-only files in inactive slot]
    H --> L[Healthchecks then route switch]
    K --> L
```

For each declared application secret the engine builds a Compose override that mounts a read-only file in the designated service:

```text
/run/secrets/provider_api_key
```

The application must read this file. For example, Go code can use `os.ReadFile("/run/secrets/provider_api_key")` and pass the result to its provider client without logging it. The engine does **not** inject secret values into environment variables, images or GitHub Actions.

Versioned snapshots are persisted on the **Docker host** beneath `.bluegreen/secrets/` to preserve restart and rollback behavior. Protect host access and storage. Proxy socket and AppRole credentials are **not** mounted into the application containers.

## 6. Rotation and rollback

The project-specific systemd timer checks KV v2 versions **every five minutes**. When a required secret version changes, the engine can prepare the inactive slot with the **same pinned application images**, mount the new snapshot, verify health and switch traffic. It does not deploy a new OCI release automatically.

The former active slot retains its snapshot for rollback after a successful cutover, until a subsequent operation invalidates that slot before reusing it. Interrupted operations recover the last committed release; see [transaction recovery](README.md#transaction-recovery). After an explicit `bluegreen rollback`, automatic secret reconciliation is paused until the next manually initiated successful deployment, preventing immediate reapplication of the version that was rolled back.

A route/secret rollback does **not** reverse database migrations, external side effects or revoke credentials at the external provider. Incident-driven credential revocation remains an administrator responsibility.

## 7. Validation boundaries

| Check | What it proves | What it does not prove |
| --- | --- | --- |
| `bluegreen secrets plan` | Declared requirements and OpenBao references, without accessing values | Existence of GitHub credentials or KV values |
| `repository-secrets` CI job | Required GitHub repository secrets are present | Credentials actually work or OpenBao is reachable |
| Reusable `blue-green` validation | Files, services, Compose and reference structure | Running container health or production OpenBao readiness |
| `bluegreen secrets check` on host | Real referenced KV values can be resolved through project proxy | Application functionality or provider access |
| Actual deployment | Mounted values, lifecycle and healthchecks before routing | Reversibility of database migrations or external effects |

Related documentation: [deployment lifecycle](README.md), [main README](../README.md), [OpenBao proxy](../internal/openbao/provision.go), [secret delivery](../internal/deploy/secrets.go), [OpenBao integration tests](../.github/workflows/test-openbao.yml).

The reconciler uses the host-wide `/usr/local/bin/bluegreen` installed by the server installer. Before switching an existing installation to the new workflows, explicitly migrate any older systemd reconciliation unit that invokes a per-project binary; stop its timer, verify that no reconciliation or deployment is running, install the matching host engine, update the unit's executable and condition path, reload systemd and re-enable the timer. Existing divergent units are not silently overwritten by proxy setup.
