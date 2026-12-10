# Secrets lifecycle

[Getting started](getting-started.md) · [Deployment lifecycle](README.md) · [Español](secrets.es.md)

GitHub Actions secrets authenticate SSH and OCI access. OpenBao stores application and infrastructure values. These are separate trust boundaries: CI validates references and credential presence, never real application values.

## 1. Local repository: declare the contract

Before committing, use the installed client to declare the HTTPS address and names for each service:

```bash
bluegreen configure --openbao-url https://bao.example.com --env-file .env --env-service api
```

Select the appropriate dotenv file for each service. Only names are read. The generated Compose replaces the selected local env_file dependency and preserves explicit variable mappings, such as POSTGRES_PASSWORD sourced from DB_PASSWORD. The original source Compose and dotenv are unchanged. Names-only templates are suitable when there is no corresponding env_file to remove. The installer-managed contract uses the KV v2 mount `kv`.

Example declaration in `deploy/bluegreen.yml`:

```yaml
openbao:
  address: https://bao.example.com
  mount: kv
  secrets:
    - service: api
      name: database_password
      path: env/api
      field: DATABASE_PASSWORD
      environment: DATABASE_PASSWORD
```

The optional `environment` field explicitly selects container environment delivery; a reference without it is a read-only file secret. Environment references may target application or shared infrastructure services. Explicit file secrets target application services.

Run `bluegreen config check`, commit, open a PR, configure the GitHub secrets and merge. Never commit dotenv values, writer files or production credentials. Projects without OpenBao references do not resolve application secrets.

## 2. Deployment server: provision the backend

Run the server installer as administrator and choose managed OpenBao (default) or external OpenBao. The project's planned address must match the chosen HTTPS origin. Managed mode uses `--openbao-domain HOST`; external mode uses `--external-openbao HTTPS_ORIGIN` and an authorized administrator token file (`--admin-token-file FILE`). Both use the same scoped enrollment and runtime proxy.

Managed mode installs persistent single-node Raft storage at `/var/lib/bluegreen/openbao`, uses a dedicated network shared only with Edge, and binds administration to host loopback. The configured DNS domain points to the host. Edge terminates public TLS and forwards only the authenticated import-related KV and AppRole endpoints over verified upstream TLS; administration endpoints are not published. DNS and certificate issuance remain prerequisites.

The first initialization requires an explicit recovery destination (`--recovery-file FILE`) in an administrator-owned mode-0700 directory outside engine-managed paths. The generated mode-0600 bundle contains five Shamir shares (threshold three) and the initial root token. Distribute and protect these offline under independent custody; the engine does not keep a root token in its managed state. After a restart, the administrator explicitly unseals:

```bash
sudo bluegreen server openbao unseal --recovery-file FILE
```

OpenBao is single-node, not HA. Protect backups and host storage. Internal TLS certificate renewal is explicit. External enrollment requires a trusted HTTPS instance and authority to create or verify the KV mount, policies and AppRoles.

The installer creates one read-only runtime identity and one write-scoped import identity per project. It installs the OpenBao proxy and reconciliation timer. The writer JSON is generated in the administrator's protected directory beside the recovery or admin token file by default; `--writer-file FILE` selects its exact destination. Transfer only the writer JSON securely to the developer. It contains project/address-bound AppRole credentials, not a root token. Keep it outside Git. Reinstallation with identical settings preserves identities and refuses divergent configuration.

## 3. Local repository: seed values

Keep the writer JSON owned by the developer with mode 0600, outside the repository. After merging and provisioning the server:

```bash
BAO_WRITER_FILE="$HOME/.config/bluegreen/miapi-writer.json" bluegreen secrets import --env-file .env
```

The importer uses the stored address, no SSH and no local OpenBao CLI. It authenticates, shows field names and destination paths for confirmation, writes declared values using KV v2 CAS and revokes its temporary token. Explicit scoped `BAO_TOKEN` or `BAO_TOKEN_PATH` credentials are also supported for existing authorized sessions; use exactly one authentication source. For a private CA set `BAO_CACERT` to the trusted certificate. Undeclared fields fail before contacting OpenBao. Identical repeated imports create no extra KV version; changes require `--update`. Writes to different service paths are not a single transaction. No tracked files are modified.

## 4. Release and runtime

Publish a GitHub Release from the merged main commit. The server verifies that the declared OpenBao address matches its enrollment and reads values through the project's read-only Unix-socket proxy. Missing values prevent deployment. The engine creates private, versioned Compose overlays and file snapshots, never uploads values through GitHub Actions, and delivers environment references to the intended containers. No change to application code is required for environment delivery. File references require application support for reading files under `/run/secrets`.

Environment variables are visible to users with privileged Docker access and to the receiving process. Restrict Docker access, protect deployment storage and do not dump container configuration or environment in logs. The server-local .env remains for non-secret engine/Compose settings only.

Application-only secret changes can be reconciled against the active release without rebuilding images. Shared infrastructure credentials require explicit deployment for changes; automated reconciliation must not restart shared stateful services. Rollback restores the retained application slot and its secret snapshot, not shared infrastructure, database credentials, schema or data.

## 5. Operations and validation

- Local: `bluegreen secrets plan` reports declared requirements without reading values.
- Server: `bluegreen secrets check` validates required live references through the project proxy.
- Server: `bluegreen secrets reconcile --project NAME --dir PATH` checks the currently active application contract; the timer never follows a new release automatically.
- Explicit file references can be declared with `bluegreen secrets add --service SERVICE --name NAME --mount kv --path PATH --field FIELD`. Provision their values separately through an authorized OpenBao interface. The server-local `secrets list` and `secrets fields` commands discover names only.
- An independently provisioned AppRole can be configured explicitly using `sudo bluegreen secrets setup --project NAME` on the deployment server. This configures its proxy, not the complete managed onboarding lifecycle.

GitHub PR validation does not test production connectivity or actual values. The native server acceptance and real OpenBao integration workflows test provisioning, TLS, isolation, import and container delivery. Production compatibility, volume migration, DNS and credential custody must be verified for the target host.
