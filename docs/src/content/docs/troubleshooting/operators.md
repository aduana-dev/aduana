---
title: For operators
description: Problems with clusters, agents, the backend and its dependencies, with their causes and fixes.
sidebar:
  order: 2
---

Each entry starts with what you see. Messages are quoted as aduana writes them; parts in angle brackets, such as `<app>`, are filled in with real names.

These problems come from the platform: clusters, agents, the database, the registry, scanning, or a local development setup. For problems with apps, see [Troubleshooting for users](/docs/troubleshooting/users/).

## Clusters & agents

### "Unreachable, deploys will wait"

**Symptom:** The canvas shows **Unreachable, deploys will wait**, or **Clusters** shows **Waiting for agent**. Viewing logs fails with `this environment's cluster isn't connected right now`.

**Cause:** The cluster's agent isn't connected. It may not be running, may not reach the backend, or may never have enrolled.

**Fix:** For operators:

1. Check the agent pod in `aduana-system` and its logs.
2. Check that the cluster can reach `ADUANA_AGENT_URL` over HTTPS, including WebSocket upgrades on `/api/v1/agent/connect` through any proxy.
3. If the agent never enrolled, or its identity Secret was deleted, choose **Re-enroll** on **Clusters** and apply the new manifest.

Running apps keep running while the agent is away. Deploys wait and go out when it reconnects.

### "enrollment refused"

**Symptom:** The agent never connects, and its logs show `enrollment refused with status 401; the token may be expired or used`, or `no enrollment token is installed`.

**Cause:** An enrollment token works once and expires after one hour. The backend answers `this token is invalid, expired, or already used`.

**Fix:** On **Clusters**, choose **Re-enroll** to get a new manifest with a fresh token, and apply it within the hour. Do the same if the agent logs `stored identity is damaged; re-enroll this cluster`.

### "… needs the cluster agent at version X or later"

**Symptom:** A setting or deploy fails with a message such as:

- `volumes need the cluster agent at version 0.7.0 or later. Ask an admin to upgrade <cluster>`
- `blue/green needs the cluster agent at version 0.3.1 or later. Ask an admin to upgrade <cluster>`
- `starting all instances together needs the cluster agent at version 0.8.1 or later. Ask an admin to upgrade <cluster>`
- `a build context or target needs the build cluster's agent at version 0.10.0 or later. Ask an admin to upgrade <cluster>`

**Cause:** The cluster's agent is older than the feature.

**Fix:** On **Clusters**, choose **Update agent** and apply the manifest. The agent keeps its identity. Applying the full manifest also brings the RBAC that 0.7.0 (volumes) and 0.9.0 (capacity) need. See [Upgrade an agent](/docs/operator/deployment/upgrade-agent/).

### Agents rejected after a restart

**Symptom:** After the backend restarts with new settings, every agent fails to connect, and builtin secrets can't be read.

**Cause:** `ADUANA_MASTER_KEY` changed. The platform's signing key and the builtin secret store are both derived from it.

**Fix:** Put the original key back. There's no way to rotate it while keeping enrolled agents and stored secrets.

### "database is unreachable"

**Symptom:** Every request fails with 503 `database is unreachable`.

**Cause:** The backend can't reach Postgres.

**Fix:** Check that Postgres is running and that `ADUANA_DATABASE_URL` is right.

## Networking & domains

### A public URL hangs, then returns 503

**Symptom:** The app is live, but its URL waits a long time and then fails with 503.

**Cause:** Usually the cluster's **Gateway proxy namespace** doesn't match your Gateway implementation. Environment NetworkPolicies only let traffic in from that namespace.

**Fix:** On **Clusters**, set **Gateway proxy namespace** to where the gateway's proxy pods run. For Envoy Gateway that's `envoy-gateway-system`. Locally, also run `make tunnel` and add the host to `/etc/hosts`.

## Builds & CI

### "this cluster needs a registry before it can build apps"

**Symptom:** Adding a repo app fails with `this cluster needs a registry before it can build apps. Ask your Platform team`.

**Fix:** On **Clusters**, set the cluster's **Image registry**. See [Register a cluster](/docs/operator/deployment/register-a-cluster/).

### Builds fail on an old cluster

**Symptom:** Repo builds fail at once on a cluster whose agent hasn't been updated in a while.

**Cause:** Older agents lack the `aduana-builds` namespace and its permissions.

**Fix:** Update the agent from **Clusters**, then build again.

## Security scanning

### "the security gate needs the agent at … or later"

**Symptom:** A deploy is refused with `<app> can't deploy: the security gate needs the agent at <version> or later on <cluster> to scan its image. Ask an admin to update it.`

**Cause:** Scanning needs agent 0.5.0, and blocking secrets needs 0.6.1.

**Fix:** Update the agent from **Clusters**.

### "The platform's Trivy … can't read the package list"

**Symptom:** Scans fail with `The platform's Trivy (<version>) can't read the package list the cluster's scanner (<image>) wrote. Run the same Trivy version in both: rebuild the backend image, or change ADUANA_TRIVY_IMAGE.`

**Cause:** The backend's `trivy` is older than the scanner image clusters use.

**Fix:** Install a `trivy` at least as new as `ADUANA_TRIVY_IMAGE` next to the backend. With Compose, run `docker compose up -d --build backend`. The first match downloads the database, so the backend needs outbound HTTPS to `ghcr.io`, or a mirror in `ADUANA_TRIVY_DB_REPOSITORY`.

## Volumes

### Volume usage stays empty

**Symptom:** The volume shows no usage, and growing it doesn't take effect.

**Cause:** The cluster's StorageClass doesn't report usage or support expansion. On minikube, the default `hostPath` class does neither.

**Fix:** Use a StorageClass that supports both. On minikube, enable the `csi-hostpath-driver` addon.

## Local development

### The backend doesn't restart under make watch

**Symptom:** After a save, the backend logs `Build failed. Waiting for the next change.`

**Cause:** The backend doesn't compile.

**Fix:** Read the compiler error above that line, fix it, and save. The container restarts on the next save.

### The backend refuses to start

**Symptom:** The backend exits at startup with a message such as:

- `ADUANA_MASTER_KEY must be 32 bytes, base64-encoded`
- `ADUANA_OIDC_ISSUER is required: people sign in through your IdP`
- `ADUANA_OIDC_CLIENT_ID is required`
- `ADUANA_ROLE_ADMIN_SG is required: name the IdP group whose members are Admins`
- `<VAR> must name at least one IdP group`
- `<VAR> doesn't name a role: use ADUANA_ROLE_<ROLE>_SG, such as ADUANA_ROLE_ADMIN_SG`

**Fix:** For the key, generate one with `openssl rand -base64 32`. `make watch` does this for you when it creates `.env`. For sign-in, set the OIDC issuer and client ID, and `ADUANA_ROLE_ADMIN_SG` to your Admins' group. A role variable needs at least one group, and its name must end in `_SG`. See [Set up sign-in](/docs/operator/deployment/identity/).

### Someone can't sign in: "None of your identity provider groups gives access to Aduana"

**Cause:** None of the person's groups is in an `ADUANA_ROLE_<ROLE>_SG` variable, or the names don't match the groups claim exactly. With Entra ID, the claim holds group object IDs unless you configure it otherwise.

**Fix:** Add the person to a mapped group, or add their group to a variable and restart the backend. The audit log records the failed sign-in with reason `no_role`. See [Roles from IdP groups](/docs/operator/deployment/identity/#roles-from-idp-groups).

### Backend tests pass but didn't run

**Symptom:** `go test ./...` in `backend/` passes in seconds. With `-v`, tests show `ADUANA_TEST_ADMIN_URL is not set`.

**Fix:** Run `make test`, or set `ADUANA_TEST_ADMIN_URL`. See [Testing](/docs/contributing/testing/).
