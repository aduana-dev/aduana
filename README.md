<div style="display: flex; justify-content: center; align-items: center; gap: 12px;">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/src/assets/brand/logo-dark.svg">
    <img alt="aduana" src="docs/src/assets/brand/logo-light.svg" height="64">
  </picture>
  <h1 style="border: none; padding-top: 10px">Aduana</h1>
</div>

An internal developer platform. Developers ship apps from a visual canvas without needing to know Kubernetes runs them. Teams can ship from an image or a Git push, connect apps on a live canvas, read logs, roll back, use custom domains, and require deploy approval.

## Run it locally

You need Docker.

```bash
make watch
```

This creates `.env` on first run, starts Postgres, Dex, the backend, and the frontend, and reloads on save. Open http://localhost:5173 and choose **Continue with Dev SSO**. Sign in to Dex as `user` / `user` or `admin` / `admin`.

To run the apps on your machine instead, you need Go 1.27, Node 26, and pnpm. Run `make deps`, then `make backend` and `make frontend` in two terminals, after `pnpm install` in `frontend/`.

To attach a local cluster, run `make cluster` and `make agent-image`, then register it on the Clusters page. See the docs for the full walkthrough.

## Deploy

The Helm chart in `charts/aduana` runs the backend, the web UI and the docs on Kubernetes. See the docs' [Install with Helm](docs/src/content/docs/operator/deployment/helm.mdx) page for the prerequisites, values and upgrades.

```bash
helm install aduana oci://ghcr.io/<owner>/charts/aduana \
  --namespace aduana --create-namespace -f aduana-values.yaml
```
