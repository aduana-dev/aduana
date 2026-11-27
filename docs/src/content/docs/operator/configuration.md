---
title: Configuration reference
description: Every environment variable the aduana backend, the agent and the build tooling read, with defaults.
sidebar:
  order: 1
---

aduana is configured only through environment variables. There are no config files and no command-line flags. The backend reads its settings in `backend/internal/config/config.go`. The agent reads its two in `agent/cmd/aduana-agent/main.go`.

The backend checks its settings at startup and refuses to start, listing every problem, when a required value is missing or invalid. Boolean settings are on only when set to exactly `true`, except `ADUANA_SCANNING`, which is on unless set to exactly `off`.

## Core

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_HTTP_ADDR` | `:8080` | Address the backend listens on. |
| `ADUANA_DATABASE_URL` | Required | PostgreSQL connection URL for the `aduana_app` role, which serves requests. |
| `ADUANA_MIGRATE_DATABASE_URL` | Required | PostgreSQL connection URL for the `aduana_owner` role, which runs migrations at startup and keeps audit partitions. |
| `ADUANA_PUBLIC_URL` | Required | The absolute URL people use, such as `https://aduana.example.com`. A trailing slash is removed. Cookies are `Secure` only when it starts with `https://`. Builds the OIDC redirect URL and Git webhook URLs. |
| `ADUANA_MASTER_KEY` | Required | 32 random bytes, base64-encoded. Generate with `openssl rand -base64 32`. Every key aduana uses derives from it. Never change it on a running installation. |
| `ADUANA_TRUST_PROXY_HEADERS` | `false` | When `true`, the client address recorded in the audit log comes from the rightmost `X-Forwarded-For` entry. Turn on only when clients can reach the backend through your proxy alone. |

## Agents

These backend settings shape the install manifest and the expected agent version.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_AGENT_URL` | `ADUANA_PUBLIC_URL` | Where agents dial. Written into each install manifest as `ADUANA_PLATFORM_URL`. Set it when clusters reach aduana by another address. |
| `ADUANA_AGENT_IMAGE` | `aduana-agent:dev` | The agent image written into install manifests. The default only exists in local development clusters. Set it to an image you've pushed. |
| `ADUANA_AGENT_PULL_SECRET` | None | A `.dockerconfigjson` document for pulling a private agent image. When set, install manifests add it as the Secret `aduana-agent-pull` in `aduana-system` and the agent pod uses it. Use a token that can only read packages. |
| `ADUANA_AGENT_VERSION` | `0.10.0` | The agent version this backend expects. Clusters reporting a different version show **Update available**. Keep it the same as the agent image's version. |

The agent itself reads only these. It has no flags and no config file.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_PLATFORM_URL` | Required | aduana's address, `http` or `https`. The agent enrolls at `/api/v1/agent/enroll` and connects to `/api/v1/agent/connect` over `ws` or `wss`. Set by the install manifest. |
| `ADUANA_ENROLLMENT_TOKEN` | None | Single-use enrollment token, read from the Secret `aduana-agent-enrollment`. Needed until the agent has enrolled. Read only at startup. |

## Secrets and Vault

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_SECRET_STORE` | `builtin` | Where app secret values live: `builtin` (encrypted in Postgres) or `vault`. Choose before anyone saves a secret; there is no migration between them. |
| `ADUANA_VAULT_ADDR` | None | Vault's address, such as `https://vault.example.com:8200`. Required when the store is `vault`. |
| `ADUANA_VAULT_MOUNT` | `secret` | The KV v2 mount. Secrets go to `<mount>/data/aduana/secrets/<id>`. |
| `ADUANA_VAULT_AUTH` | `kubernetes` | How the backend signs in: `kubernetes`, `approle` or `token`. |
| `ADUANA_VAULT_ROLE` | None | The Kubernetes auth role, or the AppRole role ID. |
| `ADUANA_VAULT_SECRET_ID` | None | The AppRole secret ID. |
| `ADUANA_VAULT_TOKEN` | None | A fixed token, used with `ADUANA_VAULT_AUTH=token`. Development only. |

See [Use Vault for secrets](/docs/operator/deployment/vault/).

## Sign-in

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_ADMIN_EMAIL` | None | Email of the local Admin. Required on the first start, when no local user exists. Ignored afterwards. |
| `ADUANA_ADMIN_PASSWORD` | None | Temporary password of the local Admin, changed at first sign-in. Required on the first start. Ignored afterwards. |
| `ADUANA_OIDC_ISSUER` | None | The OIDC issuer URL. Setting it turns on single sign-on. |
| `ADUANA_OIDC_CLIENT_ID` | None | The OIDC client ID. Required when `ADUANA_OIDC_ISSUER` is set. |
| `ADUANA_OIDC_CLIENT_SECRET` | None | The OIDC client secret. |
| `ADUANA_OIDC_GROUPS_CLAIM` | `groups` | The ID token claim that lists a person's groups. Also requested as a scope. |
| `ADUANA_OIDC_LABEL` | `Single sign-on` | Button text on the sign-in page: **Continue with &lt;label&gt;**. |

See [Set up sign-in](/docs/operator/deployment/identity/).

## Scanning

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_SCANNING` | on | Set to `off` to turn off scanning. No scans run and no security gate blocks deploys. |
| `ADUANA_TRIVY_IMAGE` | `aquasec/trivy:0.76.2` | The scanner image clusters run to list an image's packages and search for secrets. |
| `ADUANA_TRIVY_PATH` | `trivy` | The Trivy binary the backend runs to match vulnerabilities. Must be the same version as `ADUANA_TRIVY_IMAGE`, or newer. |
| `ADUANA_TRIVY_CACHE_DIR` | `$TMPDIR/aduana-trivy` | Where the backend's Trivy keeps its vulnerability database. Use a persistent directory. Barely used with `ADUANA_TRIVY_SERVER`. |
| `ADUANA_TRIVY_DB_REPOSITORY` | Trivy's default | A mirror of the vulnerability database, passed to Trivy as `--db-repository`. Used by the backend only, and ignored with `ADUANA_TRIVY_SERVER`: give the mirror to the server instead. |
| `ADUANA_TRIVY_SERVER` | Not set | A Trivy server (`trivy server`), such as `http://trivy:4954`. The backend's Trivy then matches against the server's database and keeps none of its own, so backend replicas need no volume. Run the server at the same Trivy version as the backend. The Helm chart sets this up. |
| `ADUANA_TRIVY_SERVER_TOKEN` | Not set | The token the Trivy server expects (its `TRIVY_TOKEN`). |
| `ADUANA_SCAN_STORAGE_REQUEST` | `2Gi` | Ephemeral storage each scan pod requests, as a Kubernetes quantity. |
| `ADUANA_SCAN_STORAGE_LIMIT` | `10Gi` | Ephemeral storage limit of each scan pod. |

See [Builds and scanning](/docs/operator/architecture/builds-and-scanning/).

## Audit

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_AUDIT_RETENTION_MONTHS` | `12` | How many months of audit records to keep. Older monthly partitions are dropped once a day. Must be a whole number of at least 1. |

## Development

These are for development and tests. Don't set them on a real installation.

| Variable | Read by | Default | Description |
| --- | --- | --- | --- |
| `ADUANA_DEV_ADMIN_LOGIN` | Backend | `false` | Adds a one-click **Continue as local Admin (dev)** button that skips password and two-step sign-in. Refused unless `ADUANA_PUBLIC_URL` is `http://localhost`, `http://127.0.0.1` or `http://[::1]`, and needs `ADUANA_ADMIN_EMAIL`. |
| `ADUANA_TEST_ADMIN_URL` | Backend tests | None | A PostgreSQL superuser URL. Database tests create a private database each through it, and skip silently without it. `make test` sets it for the Compose Postgres. |
| `ADUANA_CLUSTER_NAME` | `deploy/dev/minikube.sh`, `deploy/dev/registry.sh` | `aduana-dev` | The minikube profile to create or use. |
| `ADUANA_K8S_VERSION` | `deploy/dev/minikube.sh` | `v1.33.1` | Kubernetes version of the local cluster. |
| `ADUANA_API_URL` | Vite dev server | `http://127.0.0.1:8080` | Where `pnpm dev` proxies `/api`. |
| `ADUANA_DOCS_URL` | Vite dev server | `http://127.0.0.1:4321` | Where `pnpm dev` proxies `/docs`. |

## Build time

| Variable | Read by | Default | Description |
| --- | --- | --- | --- |
| `ADUANA_DOCS_SITE` | `docs` build (`astro.config.mjs`) | `http://localhost:5173` | The public URL the docs are served under, without `/docs`. Used for absolute links, the sitemap and the `llms.txt` files. Set it when you run `pnpm build` for a real installation. |
