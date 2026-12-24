<div style="display: flex; justify-content: center; align-items: center; gap: 12px;">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/src/assets/brand/logo-dark.svg">
    <img alt="aduana" src="docs/src/assets/brand/logo-light.svg" height="64">
  </picture>
  <h1 style="border: none; padding-top: 10px">Aduana</h1>
</div>

An internal developer platform. Developers ship apps from a visual canvas without needing to know Kubernetes runs them. Teams can ship from an image or a Git push, connect apps on a live canvas, read logs, roll back, and require deploy approval.

## Try it

With [Lima](https://lima-vm.io/) installed (`brew install lima`), this sets up a release of aduana and a cluster for it to deploy to, in two virtual machines that leave your machine untouched:

```bash
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- --version 0.12.1
```

See [Quick install](docs/src/content/docs/operator/deployment/quick-install.md) for what it creates and how to remove it.

## Run it locally

You need Docker.

```bash
make watch
```

This creates `.env` on first run, starts Postgres, Dex, the backend, and the frontend, and reloads on save. Open http://localhost:5173 and choose **Continue with Dev SSO**. Sign in to Dex as `user` / `user` or `admin` / `admin`.

For webhooks, GitHub App callbacks or MCP clients that must reach aduana from outside, run a tunnel: the `cloudflared` service connects with `TUNNEL_TOKEN` from `.env`, and the tunnel should point at `http://frontend:5173`. Set `ADUANA_PUBLIC_URL` to the tunnel's address and `ADUANA_ALTERNATE_URLS=http://localhost:5173`, so both addresses sign in, and add the tunnel's callback URL to `deploy/dev/dex.yaml`. The UI and docs dev servers accept any host, so the tunnel needs no other change. Dex is exposed through the same tunnel at `https://aduana-oidc.brunocasc.io/dex`: add a public hostname `aduana-oidc.brunocasc.io` → `http://dex:5556` in the Cloudflare dashboard. That address is the OIDC issuer in `.env` and `deploy/dev/dex.yaml`, so the browser and the backend both use it, and local sign-in at `localhost:5173` also needs the tunnel to be up. Dex's dev passwords are public with this setup.

To run the apps on your machine instead, you need Go 1.27, Node 26, and pnpm. Run `make deps`, then `make backend` and `make frontend` in two terminals, after `pnpm install` in `frontend/`.

To attach a local cluster, run `make cluster` and `make agent-image`, then register it on the Clusters page. See the docs for the full walkthrough.

## Deploy

The Helm chart in `charts/aduana` runs the backend, the web UI and the docs on Kubernetes. See the docs' [Install with Helm](docs/src/content/docs/operator/deployment/helm.mdx) page for the prerequisites, values and upgrades.

```bash
helm install aduana oci://ghcr.io/<owner>/charts/aduana \
  --namespace aduana --create-namespace -f aduana-values.yaml
```
