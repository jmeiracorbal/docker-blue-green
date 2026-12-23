---
name: blue-green-secrets
description: Manage Blue-Green secrets. Use when declaring secret fields, importing values into OpenBao, connecting a project to a server with an invitation code, configuring registry credentials or repository secrets, rotating tokens, or diagnosing deploys that fail reading secrets.
---

# Blue-Green secrets

The contract holds references, never values. Values live in the server's
OpenBao; CI and Git never see them.

## Flow

1. The server administrator runs `sudo bluegreen server invite <project>`; it
   prints a one-use connection code valid for 15 minutes. The project name must
   match `project:` in `deploy/bluegreen.yml`.
2. `bluegreen configure --connect --env-file FILE --env-service SERVICE`
   consumes the code and declares which dotenv fields are secrets for which
   service. The credential is stored outside the repository.
3. Compose keeps an empty placeholder for each secret
   (`API_KEY: ""`); the reference lives in `deploy/bluegreen.yml`.
4. Commit and merge the contract. Then import the values from the user's own
   file: `bluegreen secrets import --env-file FILE` (it asks for confirmation).
5. `bluegreen secrets check` on the trusted server verifies readiness;
   `bluegreen secrets plan` shows what CI will require.

Secrets map by variable **name**. A name that is both declared in OpenBao and
given a literal in Compose is an error: the literal would be committed.

## GitHub repository secrets

The generated gate requires `SERVER_SSH_PRIVATE_KEY`, `OCI_REGISTRY_PULL_USERNAME`
and `OCI_REGISTRY_PULL_TOKEN` whenever remote deployment is enabled. Set each
with the value on stdin so it never appears in a command line or history, for
example `gh secret set NAME --repo OWNER/REPO < file`. For the registry token
prefer a token with read-only package scope, and test it with `docker login`
before storing it.

## Rules

- Never print, echo, log or paste secret values, in chat or in files. Do not
  copy them into the scratchpad.
- Never generate or invent a value to make a check pass. Ask the user for the
  real one, or have them import it themselves.
- A token that appeared in a conversation or a log is compromised: tell the user
  to rotate it.
- Rotating means updating the value in OpenBao (`secrets import`) or the
  GitHub secret, then publishing a release so slots restart with it.
