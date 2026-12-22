# Secrets lifecycle

[Getting started](getting-started.md) · [Deployment lifecycle](README.md) · [Español](secrets.es.md)

GitHub Actions secrets authenticate SSH and OCI access. OpenBao stores application and infrastructure values. These are separate trust boundaries: CI validates references and credential presence, never real application values.

## 1. Server: configure shared infrastructure and invite

Run the server installer before creating a project. Managed OpenBao uses a host DNS name with trusted TLS; the external mode uses an existing HTTPS instance. The host configuration is independent of projects. Managed storage is single-node persistent Raft under `/var/lib/bluegreen/openbao`, not high availability.

The administrator designates a protected recovery file (root-owned directory 0700, file 0600) for five Shamir shares with threshold three and the initial root token, or an authorized administrator token file for an existing instance. Custody remains outside managed engine state. After a sealed restart, explicitly unseal with `sudo bluegreen server openbao unseal --recovery-file FILE`. Protect backups and keep recovery material offline when not needed.

```bash
sudo bluegreen server invite miapi
```

The server prepares the project directory, project-scoped reader role, proxy and reconciliation timer, and issues a per-client writer SecretID using native OpenBao Response Wrapping. The connection code expires in 15 minutes and can be consumed only once. Transfer it securely. The administrator credential file must be available when issuing invitations. No writer file is exported.

## 2. Local repository: declare the contract

```bash
bluegreen init
bluegreen configure
```

Select the dotenv file and service, then paste the server connection code when prompted. For explicit configuration, use `bluegreen configure --connect --env-file .env --env-service api` and supply the code on stdin. The client verifies the wrapping creation path and HTTPS, consumes the code, checks AppRole authentication and saves its own protected credential outside Git. Only the stable enrollment binding, names and reference mappings are saved in the project contract; the endpoint comes from enrollment and remains in the protected local connection. Never commit dotenv values or credentials.

The generated Compose removes the selected local env_file dependency and preserves explicit aliases. References with `environment` deliver environment variables; other references deliver read-only files under /run/secrets. Validate with `bluegreen config check`, commit, open a PR, configure GitHub secrets and merge.

## 3. Local repository: seed values

```bash
bluegreen secrets import --env-file .env
```

The client automatically authenticates using the saved project connection, previews variable names, writes using KV v2 CAS and revokes the temporary token. Use operating-system TLS trust for private certificates. Undeclared fields fail before connecting. Repeated identical imports do not create new versions; changed values require `--update`. Writes across service paths are not a single transaction. No tracked files change.

### Reconfiguration

Use `sudo bluegreen server configure` to reconcile the server as a whole. A managed hostname change retains the OpenBao instance, roles, secret versions and immutable project contracts. The developer consumes a new invitation using `bluegreen configure --connect` to replace the local connection. The old hostname is not retained as a fallback. DNS and trusted HTTPS must work before the new configuration is committed.

## 4. Release and runtime

Publish a GitHub Release from the merged main commit. The server verifies that the stable OpenBao binding matches its enrollment and reads values through the project's read-only Unix-socket proxy. Missing values prevent deployment. The engine creates private, versioned Compose overlays and file snapshots, never uploads values through GitHub Actions, and delivers environment references to the intended containers. No change to application code is required for environment delivery. File references require application support for reading files under `/run/secrets`.

Environment variables are visible to users with privileged Docker access and to the receiving process. Restrict Docker access, protect deployment storage and do not dump container configuration or environment in logs. The server-local .env remains for non-secret engine/Compose settings only.

Application-only secret changes can be reconciled against the active release without rebuilding images. Shared infrastructure credentials require explicit deployment for changes; automated reconciliation must not restart shared stateful services. Rollback restores the retained application slot and its secret snapshot, not shared infrastructure, database credentials, schema or data.

## 5. Operations and validation

- Local: `bluegreen secrets plan` reports declared requirements without reading values.
- Server: `bluegreen secrets check` validates required live references through the project proxy.
- Server: `bluegreen secrets reconcile --project NAME --dir PATH --env-file FILE` checks the currently active application contract; the timer never follows a new release automatically.
- Explicit file references can be declared with `bluegreen secrets add --service SERVICE --name NAME --path PATH --field FIELD`. Provision their values separately through an authorized OpenBao interface. The server-local `secrets list` and `secrets fields` commands discover names only.

GitHub PR validation does not test production connectivity or actual values. The native server acceptance and real OpenBao integration workflows test provisioning, TLS, isolation, import and container delivery. Production compatibility, volume migration, DNS and credential custody must be verified for the target host.
