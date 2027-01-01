---
title: Configuration reference
description: Every environment variable the aduana backend, the agent and the build tooling read, with defaults.
sidebar:
  order: 1
---

aduana is configured only through environment variables. There are no config files and no command-line flags. The backend reads its settings in `backend/internal/config/config.go`. The agent reads its own in `agent/cmd/aduana-agent/main.go`. Both read the logging and OpenTelemetry variables in `obs/`.

The backend checks its settings at startup and refuses to start, listing every problem, when a required value is missing or invalid. Boolean settings are on only when set to exactly `true`, except `ADUANA_SCANNING` and `ADUANA_MCP`, which are on unless set to exactly `off`.

## Core

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_HTTP_ADDR` | `:8080` | Address the backend listens on. |
| `ADUANA_DATABASE_URL` | Required | PostgreSQL connection URL for the `aduana_app` role, which serves requests. |
| `ADUANA_MIGRATE_DATABASE_URL` | Required | PostgreSQL connection URL for the `aduana_owner` role, which runs migrations at startup and keeps audit partitions. |
| `ADUANA_PUBLIC_URL` | Required | The absolute URL people use, such as `https://aduana.example.com`. A trailing slash is removed. Cookies are `Secure` only when it starts with `https://`. Builds the OIDC redirect URL and Git webhook URLs. |
| `ADUANA_ALTERNATE_URLS` | None | Other addresses people open the UI at, comma-separated, such as `http://localhost:5173` next to a tunnel's public URL. Sign-in returns to the address in use, so register each one's `/api/v1/auth/oidc/callback` with your IdP, and cookies are `Secure` only on `https://` ones. Webhook URLs, MCP and links aduana sends out keep using `ADUANA_PUBLIC_URL`. |
| `ADUANA_MASTER_KEY` | Required | 32 random bytes, base64-encoded. Generate with `openssl rand -base64 32`. Every key aduana uses derives from it. Never change it on a running installation. |
| `ADUANA_TRUST_PROXY_HEADERS` | `false` | When `true`, the client address recorded in the audit log and used for rate limits comes from `X-Forwarded-For`. Turn on only when clients can reach the backend through your proxy alone. |
| `ADUANA_TRUSTED_PROXY_COUNT` | `1` | How many proxies in a row add to `X-Forwarded-For` before a request reaches the backend. The backend takes the entry that many places from the right. Used only with `ADUANA_TRUST_PROXY_HEADERS`. See [Client addresses](/docs/operator/deployment/frontend-and-docs/#client-addresses). |
| `ADUANA_ALLOW_INTERNAL_WEBHOOKS` | `false` | When `true`, deploy webhooks may call loopback and private addresses. Off by default, so a webhook can't make the backend reach its own host or the cluster's internal services. Turn on only for a self-hosted install whose notification targets sit on the same network. Link-local addresses, where clouds serve instance credentials, stay blocked either way. |

## Agents

These backend settings shape the install manifest and the expected agent version.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_AGENT_URL` | `ADUANA_PUBLIC_URL` | Where agents dial. Written into each install manifest as `ADUANA_PLATFORM_URL`. Set it when clusters reach aduana by another address. |
| `ADUANA_AGENT_IMAGE` | `aduana-agent:dev` | The agent image written into install manifests. The default only exists in local development clusters. Set it to an image you've pushed. |
| `ADUANA_AGENT_PULL_SECRET` | None | A `.dockerconfigjson` document for pulling a private agent image. When set, install manifests add it as the Secret `aduana-agent-pull` in `aduana-system` and the agent pod uses it. Use a token that can only read packages. |
| `ADUANA_AGENT_VERSION` | `0.24.0` | The agent version this backend expects. Clusters reporting a different version show **Update available**. Keep it the same as the agent image's version. |

The agent itself reads only these, and the variables under [aduana's own logs and telemetry](#aduanas-own-logs-and-telemetry). It has no flags and no config file.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_PLATFORM_URL` | Required | aduana's address, `http` or `https`. The agent enrolls at `/api/v1/agent/enroll` and connects to `/api/v1/agent/connect` over `ws` or `wss`. Set by the install manifest. |
| `ADUANA_ENROLLMENT_TOKEN` | None | Single-use enrollment token, read from the Secret `aduana-agent-enrollment`. Needed until the agent has enrolled. Read only at startup. |

## aduana's own logs and telemetry

These are about watching aduana itself, not the apps it runs. See [Monitor aduana itself](/docs/operator/deployment/monitoring/) for what is logged, measured and traced.

The backend and the agent both read these. An invalid value stops either from starting.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_LOG_LEVEL` | `info` | The lowest level logged: `debug`, `info`, `warn` or `error`. At `debug` the backend also logs every successful read request. |
| `ADUANA_LOG_FORMAT` | `json` | `json` writes one JSON object per line. `text` writes `key=value` lines, for reading in a terminal. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | None | Where to push traces, metrics and logs over OTLP. Empty, nothing is pushed. The per-signal `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `…_METRICS_ENDPOINT` and `…_LOGS_ENDPOINT` turn on one signal each. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` | `http/protobuf` or `grpc`. |
| `OTEL_EXPORTER_OTLP_HEADERS` | None | Headers sent with every push, as `name=value` pairs separated by commas. |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_LOGS_EXPORTER` | `otlp` | `none` turns that signal off. No other exporter is built in. |
| `OTEL_SDK_DISABLED` | `false` | `true` pushes nothing, whatever else is set. |

The OpenTelemetry SDK reads its other standard variables too, such as `OTEL_TRACES_SAMPLER`, `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_METRIC_EXPORT_INTERVAL`.

The backend sets the agents' variables through each cluster's install manifest, from these:

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_AGENT_OTLP_ENDPOINT` | None | Where every cluster's agent pushes its own telemetry: an absolute `http` or `https` URL that the clusters can reach. Written into install manifests as `OTEL_EXPORTER_OTLP_ENDPOINT`, with the cluster's ID and name as `OTEL_RESOURCE_ATTRIBUTES`. A cluster follows a change the next time its manifest is applied. |
| `ADUANA_AGENT_OTLP_PROTOCOL` | `http/protobuf` | `http/protobuf` or `grpc`. |
| `ADUANA_AGENT_OTLP_HEADERS` | None | Headers the agents send, as `name=value` pairs separated by commas. Install manifests carry them as the Secret `aduana-agent-otlp`. Needs `ADUANA_AGENT_OTLP_ENDPOINT`. |

## Sign-in

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_OIDC_ISSUER` | None | The OIDC issuer URL. Required. |
| `ADUANA_OIDC_CLIENT_ID` | None | The OIDC client ID. Required. |
| `ADUANA_OIDC_CLIENT_SECRET` | None | The OIDC client secret. |
| `ADUANA_OIDC_GROUPS_CLAIM` | `groups` | The ID token claim that lists a person's groups. Also requested as a scope. |
| `ADUANA_OIDC_LABEL` | `Single sign-on` | Button text on the sign-in page: **Continue with &lt;label&gt;**. |
| `ADUANA_ROLE_<ROLE>_SG` | None | The IdP group, or comma-separated groups, whose members get the role. `<ROLE>` is the role name in upper case with dashes turned into underscores, such as `ADUANA_ROLE_RELEASE_MANAGER_SG`. `ADUANA_ROLE_ADMIN_SG` is required. |

See [Set up sign-in](/docs/operator/deployment/identity/).

## Scanning

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_SCANNING` | on | Set to `off` to turn off scanning. No scans run and no security gate blocks deploys. |
| `ADUANA_TRIVY_IMAGE` | `aquasec/trivy:0.77.0` | The scanner image clusters run to list an image's packages and search for secrets. |
| `ADUANA_TRIVY_PATH` | `trivy` | The Trivy client binary the backend runs to match vulnerabilities on the Trivy server. Must be the same version as `ADUANA_TRIVY_IMAGE`, or newer. |
| `ADUANA_TRIVY_SERVER` | Required while scanning is on | A Trivy server (`trivy server`), such as `http://trivy:4954`. It keeps the vulnerability database and matches the scans; the backend runs only the Trivy client and keeps no database or volume. The backend refuses to start without it unless `ADUANA_SCANNING=off`. Run the server at the same Trivy version as the backend. Give a database mirror to the server, not the backend. The Helm chart sets this up. |
| `ADUANA_TRIVY_SERVER_TOKEN` | Not set | The token the Trivy server expects (its `TRIVY_TOKEN`). The Helm chart requires it while scanning is on. |
| `ADUANA_SCAN_STORAGE_REQUEST` | `2Gi` | Ephemeral storage each scan pod requests, as a Kubernetes quantity. |
| `ADUANA_SCAN_STORAGE_LIMIT` | `10Gi` | Ephemeral storage limit of each scan pod. |
| `ADUANA_SCAN_CONCURRENCY` | `3` | How many scans one cluster runs at once. More wait their turn. Each scan pulls a whole image and reserves no CPU or memory, so raise it only for clusters with room to spare. |

See [Builds and scanning](/docs/operator/architecture/builds-and-scanning/).

## Building without a Dockerfile

What [Buildpacks](/docs/operator/architecture/builds-and-scanning/#buildpacks) builds use, on every cluster. The defaults are public images that aduana doesn't maintain.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_BUILDPACK_BUILDER` | `paketobuildpacks/ubuntu-noble-builder`, pinned by digest | The builder, which holds the language toolchains. About 1.6 GB; each node downloads it once per version. |
| `ADUANA_BUILDPACK_BASE_IMAGE` | Named by the builder | The image built apps run on. Set it when you mirror the builder. |
| `ADUANA_BUILDPACK_ADDONS` | `paketocommunity/rust`, pinned by digest | Images with more buildpacks, separated by commas and tried before the builder's own. Set it to an empty value for none. |
| `ADUANA_BUILDPACK_LIFECYCLE` | `buildpacksio/lifecycle:0.21.32` | The tool that puts a newer base image under apps already built. About 30 MB. |

The builder and the Rust add-on are pinned by digest, so they change only when you upgrade aduana, and so do the language toolchains that builds use. [Automatic rebuilds](/docs/operator/architecture/builds-and-scanning/#automatic-rebuilds) of a language runtime wait for that too. To get newer runtimes as soon as Paketo releases them, set both to `latest`, such as `paketobuildpacks/ubuntu-noble-builder:latest`.

aduana follows an image given by a tag alone: it looks up what the tag points at, at most every 30 minutes, and builds with that exact version. To use a mirror, list its registry under [Image registries](/docs/operator/deployment/connections/#image-registries) and point these variables to it. The backend itself also reads the base image's manifest, so it needs access to that registry.

Other builders must support platform API 0.15 and run as user 1001. The **Static site** setting, and passing on Python and Java versions, rely on Paketo's settings.

## MCP

aduana serves MCP at `<ADUANA_PUBLIC_URL>/mcp`, so people can [connect Claude Code](/docs/user-guide/connect-claude-code/). It is its own OAuth server for that: people sign in through your IdP as usual and allow the client on a consent page; aduana issues the client's tokens. MCP needs `ADUANA_PUBLIC_URL` on HTTPS (or `localhost`) and without a path; otherwise it stays off and the backend logs why. Your proxy must send `/mcp` and `/.well-known/` to aduana; the web image and the Helm chart do.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_MCP` | on | Set to `off` to turn off the MCP endpoint, its OAuth endpoints and the consent page. |
| `ADUANA_MCP_CONNECTION_DAYS` | `7` | How long a connection lasts before the person signs in and allows the client again, 1 to 90. Roles come from IdP groups at sign-in, so this is also how long a role removed in the IdP can still be used over MCP. Disabling someone in aduana ends their connections at once. |

The OAuth endpoints and `/mcp` are rate limited per client address, per backend replica. Behind a proxy, set `ADUANA_TRUST_PROXY_HEADERS` so the limit applies to callers, not to the proxy.

## Audit

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_AUDIT_RETENTION_MONTHS` | `12` | How many months of audit records to keep. Older monthly partitions are dropped once a day. Must be a whole number of at least 1. |

## Observability

Observability is turned on per cluster, on the Clusters page, where each cluster is given the ClickHouse it writes to: its address, a database of its own, a write login and a read login. The backend never connects to that ClickHouse and receives no telemetry. It reads through the cluster's agent, so only the cluster needs a network path to it.

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_OBI_IMAGE` | `otel/ebpf-instrument:v1.0.0` | The eBPF engine (OpenTelemetry eBPF Instrumentation) that observed clusters run on every node. |
| `ADUANA_OTELCOL_IMAGE` | `otel/opentelemetry-collector-contrib:0.166.0` | The OpenTelemetry Collector that runs beside it, reads container logs and writes everything to the cluster's ClickHouse. |

## Development

These are for development and tests. Don't set them on a real installation.

| Variable | Read by | Default | Description |
| --- | --- | --- | --- |
| `ADUANA_TEST_ADMIN_URL` | Backend tests | None | A PostgreSQL superuser URL. Database tests create a private database each through it, and skip silently without it. `make test` sets it for the Compose Postgres. |
| `ADUANA_CLUSTER_NAME` | `deploy/dev/cluster.sh` | `aduana-dev` | The local cluster: the name of its Lima VM, and its name in aduana. |
| `ADUANA_K8S_VERSION` | `deploy/dev/cluster.sh` | `v1.35.12+k3s1` | The k3s release a new local cluster runs. |
| `ADUANA_CLUSTER_CPUS` | `deploy/dev/cluster.sh` | `4` | CPUs of a new local cluster's VM. |
| `ADUANA_CLUSTER_MEMORY` | `deploy/dev/cluster.sh` | `6GiB` | Memory of a new local cluster's VM. |
| `ADUANA_GATEWAY_PORT` | `deploy/dev/cluster.sh` | `443`, or `8443` or `9443` when it's taken | The port of your machine that a new local cluster serves its apps on. |
| `ADUANA_URL` | `deploy/dev/cluster.sh` | `http://localhost:5173` | The aduana that the local cluster is registered in. |
| `ADUANA_REGISTRY_PORT` | `deploy/dev/cluster.sh` | `5001` | The host port the local registry is published on, and that a new local cluster pulls from. |
| `ADUANA_CLICKHOUSE_PORT` | `deploy/dev/cluster.sh` | `8123` | The host port of the ClickHouse that the local cluster writes what it observes to. |
| `ADUANA_API_URL` | Vite dev server | `http://127.0.0.1:8080` | Where `pnpm dev` proxies `/api`. |
| `ADUANA_DOCS_URL` | Vite dev server | `http://127.0.0.1:4321` | Where `pnpm dev` proxies `/docs`. |

## Build time

| Variable | Read by | Default | Description |
| --- | --- | --- | --- |
| `ADUANA_DOCS_SITE` | `docs` build (`astro.config.mjs`) | `http://localhost:5173` | The public URL the docs are served under, without `/docs`. Used for absolute links, the sitemap and the `llms.txt` files. Set it when you run `pnpm build` for a real installation. |
| `ADUANA_DOCS_BASE` | `docs` build (`astro.config.mjs`) | `/docs` | The path the docs are served under. Only the public docs site changes it. Leave it unset for an installation, because the UI links to the docs at `/docs`. |
