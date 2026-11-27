---
title: FAQ
description: Short answers to common questions from developers, operators and security reviewers.
sidebar:
  order: 1
---

## Users

### Do I need to know Kubernetes to use aduana?

No. You add apps to a canvas, connect them, set variables and secrets, and deploy. aduana writes the Kubernetes objects for you. See [Getting started](/docs/user-guide/getting-started/).

### Why is my image refused?

There are two common reasons:

- **The registry isn't allowed.** Image apps may only use registries listed on **Image Registries**. Docker Hub, `ghcr.io`, `gcr.io` and `mcr.microsoft.com` are allowed by default. Anything else is refused with `<app> can't run <image>: <host> isn't an allowed image registry. Ask whoever manages image registries to add it`. Wildcards aren't supported, so `europe-docker.pkg.dev` or a regional `eu.gcr.io` each need their own entry.
- **The image runs as root.** aduana only runs images as a normal user. The app shows `This image runs as root, which isn't allowed here. Use an image that runs as a normal user.` Use a non-root variant, such as `nginxinc/nginx-unprivileged:alpine` on port 8080.

The security gate can also refuse an image. See [Security](/docs/user-guide/security/).

### Why can't I name an environment `prod`?

`prod` is kept for production. A production cluster runs only an environment named exactly `prod`, and `prod` runs only on a production cluster. Pick a cluster marked **Production** and the name fills in for you. If your organization has no production cluster yet, ask whoever manages clusters. See [Production](/docs/user-guide/production/).

Names with `-pr-` and a number, such as `staging-pr-12`, are kept for PR environments too.

### Does saving a setting change the running app?

No. Settings save automatically as a new revision, but nothing goes live until you apply the changes and deploy. The canvas shows **Apply N changes** while you have some.

### Can I get back an app I deleted?

Yes, for 7 days. Right-click an empty part of the canvas and choose **Recently deleted**.

### How do apps in different environments talk to each other?

Through external endpoints. Network rules on the canvas only name apps in the same environment.

### Why does my repo app not build on every push?

If **Wait for CI** is on, a commit builds only after every check the Git server reports on it has passed. A failed check, no result within 2 hours, or a newer commit skips it. **Build now** builds without waiting. See [Apps from repos](/docs/user-guide/apps-from-repos/).

### Is there a CLI or API token?

No. The REST API at `/api/v1` uses the browser's session cookie and a CSRF token. There are no API tokens or CLI yet. For automation, projects can send [webhooks](/docs/user-guide/webhooks/) on deploys.

## Operators

### Does aduana need access to my cluster's API server?

No. The agent in each cluster dials out to aduana over a WebSocket, at `ADUANA_AGENT_URL`. aduana never connects in, so the API server can stay private. The agent needs outbound access to the backend. See [Agent protocol](/docs/operator/architecture/agent-protocol/).

### Does aduana create clusters?

No. You bring an existing cluster with a NetworkPolicy-enforcing CNI, metrics-server, a Gateway API implementation, cert-manager and a default StorageClass. See [Cluster prerequisites](/docs/operator/prerequisites/clusters/).

### Does aduana correct drift?

No. aduana doesn't watch for or undo changes made with `kubectl`. The next deploy of that environment applies its objects again with server-side apply, which resets the fields aduana sets.

### Can I move from builtin secrets to Vault?

Not yet. There's no migration between secret stores, so choose `ADUANA_SECRET_STORE` before anyone saves a secret. Vault holds app secrets only. Git tokens and registry passwords stay encrypted in Postgres either way. See [Vault](/docs/operator/deployment/vault/).

### Can I rotate `ADUANA_MASTER_KEY`?

Not safely. Every key aduana uses is derived from it. Changing it makes every enrolled agent reject the platform and makes builtin secrets unreadable. Keep it backed up and don't change it.

### Is there a Helm chart or a production image?

Yes. CI publishes images for the backend, the web UI and docs, and the agent to GHCR, plus a Helm chart (`charts/aduana`) that runs the backend and the web UI. PostgreSQL isn't included. See [Install with Helm](/docs/operator/deployment/helm/). To run without Kubernetes, see [Backend](/docs/operator/deployment/backend/) and [Frontend and docs](/docs/operator/deployment/frontend-and-docs/).

### Can I run more than one backend replica?

Yes. Replicas pass agent events to each other through Postgres `LISTEN`/`NOTIFY`, and forward live logs to each other over an internal port. See [Running more than one replica](/docs/operator/deployment/backend/#running-more-than-one-replica).

### Can one install serve several organizations?

No. One install is one organization. Split teams with Teams and projects instead.

### How do I update an agent?

Open **Clusters**, choose **Update agent**, and apply the manifest it shows. It holds no token, so the agent keeps its identity and running apps aren't affected. See [Upgrade an agent](/docs/operator/deployment/upgrade-agent/).

### Which Git servers are supported?

Bitbucket Data Center 9.x and GitHub. Real Bitbucket and GitHub have had light testing so far.

## Security

### Do secret values pass through aduana?

They're stored by aduana: encrypted in Postgres with the builtin store, or in Vault. When they're sent to a cluster they're sealed to that agent's key and signed for one bundle, so only that agent can open them. A reference such as `${{ app.NAME }}` to another app's secret resolves inside the cluster and never passes through aduana.

### What can the agent do in my cluster?

It applies a fixed list of kinds, only in namespaces it owns, and refuses anything else even when the platform asks. It reads Secrets cluster-wide, which is a known gap. Its full RBAC is in the install manifest. See [Agent protocol](/docs/operator/architecture/agent-protocol/).

### What if someone takes over the aduana backend?

The agent verifies every bundle, build and scan against the platform's signing key. It refuses bundles for another cluster, replays of older revisions, and kinds or namespaces outside its rules, whoever signed them. The backend holds the signing key, so a compromised backend can still deploy anything those rules allow.

### Is everything audited?

Every change is recorded in the same transaction as the change, in a hash chain, with who made it. Denied attempts are recorded too. Records are kept for `ADUANA_AUDIT_RETENTION_MONTHS` (12 by default). There's no export yet.

### What leaves the cluster when an image is scanned?

The package list, as a CycloneDX SBOM. The backend matches it against Trivy's vulnerability database. For secrets found in an image, only the rule, file and line leave the cluster, never the secret.

### Are builds isolated?

Builds run as rootless BuildKit Jobs in the `aduana-builds` namespace. Their network access isn't restricted yet.
