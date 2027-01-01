<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/src/assets/brand/logo-dark.svg">
  <img alt="aduana logo" src="docs/src/assets/brand/logo-light.svg" width="88">
</picture>

# aduana

**A self-hosted platform for shipping apps from a visual canvas.**<br>
Your developers draw the system and press Deploy. It runs on your own Kubernetes clusters, and they never have to know.

[![CI](https://github.com/aduana-dev/aduana/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/aduana-dev/aduana/actions/workflows/ci.yml)
[![Latest release](https://img.shields.io/github/v/release/aduana-dev/aduana)](https://github.com/aduana-dev/aduana/releases/latest)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

[Documentation](https://docs.aduana.dev) · [Quick start](#quick-start) · [Install with Helm](https://docs.aduana.dev/operator/deployment/helm/) · [Contributing](#development)

<img alt="The canvas: a public address leads to the web app, and web and worker are both allowed to call api. Two apps have a change waiting to be deployed." src="docs/src/assets/canvas/canvas-overview-dark.png" width="860">

</div>

Each card is an app. Each line is traffic one app is allowed to send to another. Edits wait as pending changes until someone reviews and deploys them.

## What you get

- **Deploys from an image or a repo.** Run an image you already have, or build a repo from GitHub or Bitbucket Data Center on every push, with its Dockerfile or without one.
- **A canvas that is the network policy.** Apps are closed by default. Drawing a line opens a path, and removing it closes the path again.
- **Safe changes.** Review pending changes together, require approval, deploy blue/green, and roll back to any earlier revision.
- **An environment per pull request**, each with its own URLs.
- **Security checks on every image.** Images are scanned for vulnerabilities and leaked secrets, and a gate can block the risky ones.
- **Logs, metrics and traces** next to the app they belong to.
- **Claude Code support.** [Connect it over MCP](https://docs.aduana.dev/user-guide/connect-claude-code/) to inspect, change and deploy apps with your own permissions.
- **Single sign-on and an audit log** of every action, allowed or denied.

## Quick start

Try aduana on your own machine. You need about 25 GB of free disk and [Lima](https://lima-vm.io/) 2.0 or later, which you can [install on macOS, Linux or Windows](https://docs.aduana.dev/operator/deployment/quick-install/#install-lima).

```bash
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash
```

This installs the latest release, a cluster for it to deploy to and an example project, in two virtual machines. Then open http://localhost:9080, sign in as `admin` / `admin`, look around the project **Example**, and [ship your first app](https://docs.aduana.dev/user-guide/getting-started/).

To upgrade to the latest release, run the same command again. It keeps your data. To remove everything:

```bash
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- uninstall
```

On Windows, run it inside WSL2. The quick install is tested on macOS with Apple silicon, and not yet on Linux or Windows.

The passwords are public and nothing is backed up, so use this only to try aduana out. Ports, options and fixes are in the [quick install guide](https://docs.aduana.dev/operator/deployment/quick-install/).

## Run it for your team

The Helm chart runs aduana on Kubernetes. You bring a PostgreSQL database, an OIDC identity provider, and an Ingress or Gateway.

Your master key, database URLs and client secret go in a Kubernetes Secret that you create first. The chart only takes its name, never the values.

```bash
helm install aduana oci://ghcr.io/aduana-dev/charts/aduana \
  --namespace aduana -f aduana-values.yaml
```

1. [Install with Helm](https://docs.aduana.dev/operator/deployment/helm/) covers the Secret, the values file and upgrades.
2. [Cluster prerequisites](https://docs.aduana.dev/operator/prerequisites/clusters/) lists what each cluster needs before apps can run on it.
3. [Register a cluster](https://docs.aduana.dev/operator/deployment/register-a-cluster/) connects it to aduana.

## How it works

```mermaid
flowchart LR
  people(["Browser or Claude Code"]) --> aduana["aduana<br/>UI and backend"]
  aduana --- db[("PostgreSQL")]
  subgraph a ["Your cluster"]
    agentA["Agent"] --> appsA["Apps"]
  end
  subgraph b ["Another cluster"]
    agentB["Agent"] --> appsB["Apps"]
  end
  agentA -- "dials out" --> aduana
  agentB -- "dials out" --> aduana
```

An agent in each cluster opens the connection to aduana, so clusters need no inbound ports. Every deploy is signed, and the agent refuses anything forged, replayed or meant for another cluster. Secrets are encrypted at rest and sealed so that only the target cluster can open them.

Read more in [How it works](https://docs.aduana.dev/overview/how-it-works/), [Components](https://docs.aduana.dev/operator/architecture/components/) and the published [security checks and reviews](https://docs.aduana.dev/operator/security/checks/).

## Development

With Docker running:

```bash
make watch
```

This starts the whole stack and reloads on save. The first run also downloads a vulnerability database of about 2 GB. The UI is at http://localhost:5173 and the docs are at http://localhost:5173/docs/. aduana's own traces, metrics and logs are in Grafana at http://localhost:3000 (`admin` / `admin`).

Sign in as `admin` / `admin` or `user` / `user`. To receive webhooks from outside, you can [add a tunnel](docs/src/content/docs/contributing/development-setup.mdx#use-a-tunnel).

> [!CAUTION]
> Never run `docker compose down -v`. It deletes your local database.

| Command | What it does |
| --- | --- |
| `make deps` | Starts only the databases and the sign-in server, to run the apps on your machine |
| `make test` | Runs the `obs`, backend, agent and frontend tests, and builds the frontend and docs. Run `make deps` first |
| `make chart` | Lints and renders the Helm chart, and runs its tests |
| `make cover` | Runs the backend and agent tests and reports their coverage. Run `make deps` first |
| `make cluster-example` | Creates a local cluster in a [Lima](https://lima-vm.io/) VM, loads the agent into it and connects it to aduana, with a registry for builds and observability on. Run it again after changing the agent |
| `make app-examples` | Deploys an example project to that cluster |
| `make generate` | Regenerates code after a change to SQL queries or the agent protocol |
| `make scan` | Builds the images and scans them, as CI does |
| `make bench` | Measures how many people one backend serves at once, in throwaway containers. Takes about 30 minutes |

| Directory | What's in it |
| --- | --- |
| [`backend/`](backend) | API server, in Go |
| [`agent/`](agent) | The agent that runs in each cluster, in Go |
| [`proto/`](proto) | The protocol between them |
| [`frontend/`](frontend) | UI, in React and TypeScript |
| [`docs/`](docs) | Documentation site, in Astro Starlight |
| [`charts/aduana/`](charts/aduana) | Helm chart |
| [`deploy/`](deploy) | Local development setup and the web image |

Before opening a pull request, read the [development setup](https://docs.aduana.dev/contributing/development-setup/), [conventions](https://docs.aduana.dev/contributing/conventions/) and [testing](https://docs.aduana.dev/contributing/testing/) guides. [AGENTS.md](AGENTS.md) lists every check CI runs.

## License

Copyright 2026 Bruno Cascio. Licensed under the [Apache License 2.0](LICENSE).
