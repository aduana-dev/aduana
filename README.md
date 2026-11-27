# aduana

An internal developer platform. Developers ship apps from a visual canvas without needing to know Kubernetes runs them. See the [design doc](https://claude.ai/artifact/HUj1nReXVz7SLTDCC49Em5).

Status: Phase 4. Teams can ship from an image or a Git push, connect apps on a live canvas, read logs, roll back, use custom domains, and require deploy approval.

## Run it locally

You need Docker.

```bash
make watch
```

This creates `.env` on first run, starts Postgres, Dex, the backend, and the frontend, and reloads on save:

| You change | What happens |
| --- | --- |
| Frontend source | Vite hot-reloads the browser |
| `vite.config.ts`, `package.json`, or the lockfile | The frontend image rebuilds |
| Backend source or migrations | The backend recompiles and restarts |
| `go.mod` or `go.sum` | The backend image rebuilds |

If the backend doesn't compile, its logs show the error and it waits for your next save.

To run the apps on your machine instead, you need Go 1.26, Node 24, and pnpm. Run `make deps`, then `make backend` and `make frontend` in two terminals, after `pnpm install` in `frontend/`.

Open http://localhost:5173.

- **First Admin:** choose "Sign in with the local Admin account" and use `ADUANA_ADMIN_EMAIL` and `ADUANA_ADMIN_PASSWORD`. You then set a new password and enrol an authenticator app.
- **Single sign-on:** Dex signs in a fixed user, Kilgore Trout, in the IdP group `authors`. To make them an Admin, open Users, then **Roles from single sign-on**, and map the group `authors` to Admin.

## Documentation

The docs live in `docs/`, built with Astro Starlight. `make watch` runs them, and the UI serves them at http://localhost:5173/docs/. On the host, run `pnpm install` in `docs/`, then `make docs` alongside `make frontend`. The build also writes `llms.txt`, `llms-full.txt` and `llms-small.txt` for AI tools.

## Attach a local cluster

You also need minikube, kubectl, and helm.

```bash
make cluster
```

```bash
make agent-image
```

Then open Clusters, Register cluster, and use these values:

| Field | Value |
| --- | --- |
| Base domain | Any domain, such as `apps.aduana.test` |
| Gateway class | `aduana-dev` |
| Gateway proxy namespace | `envoy-gateway-system` |
| Certificate issuer | `aduana-dev` |

Save the install file and apply it:

```bash
kubectl --context aduana-dev apply -f aduana-agent.yaml
```

The cluster shows as Connected within a few seconds. Open a project, create an environment, and add an app from an image. The image must run as a normal user, such as `nginxinc/nginx-unprivileged:alpine` on port 8080.

### Add a production cluster

A second cluster, `aduana-prod`, stands in for production. Creating it leaves kubectl on `aduana-dev`. `make agent-image` loads the agent into both clusters once this one is running.

```bash
make cluster-prod
make agent-image
```

Register it as above, with a different base domain, such as `apps.aduana-prod.test`. Use the same gateway class, proxy namespace and certificate issuer. Then apply its install file:

```bash
kubectl --context aduana-prod apply -f aduana-agent.yaml
```

On the Clusters page, open it and turn on Production cluster. It then runs each project's `prod` environment, and only that one. For builds, run `make registry-prod`. For Public URLs, run `make tunnel-prod`. Both tunnels bind `127.0.0.1`, so stop `make tunnel` first.

### Open a Public URL in a browser

Without a load balancer the Gateway's address stays `<pending>`. `minikube tunnel` gives it one on `127.0.0.1`. It asks for your password to bind port 443, so leave it running:

```bash
make tunnel
```

Point your app's hostname at your machine. This edits a system file, so it asks for your password:

```bash
echo "127.0.0.1 web-staging.apps.aduana.test" | sudo tee -a /etc/hosts
```

Then open `https://web-staging.apps.aduana.test`. The dev certificate is self-signed, so the browser warns you once.

If the request hangs and then returns a 503, check that the cluster's gateway proxy namespace is `envoy-gateway-system`. You can change it on the Clusters page.

## Build from a repo locally

Older agents lack the build namespace. Follow "Upgrade an agent" first.

```bash
make registry
```

On the Clusters page, set the image registry to host `aduana-registry:5000`, username `aduana`, password `aduana-dev`, with Plain HTTP on.

`deploy/dev/fake-bitbucket.py` stands in for Bitbucket Data Center. It serves project `DEMO`, repo `app`, from `<directory>/demo/app.git`, with token `dev-token`:

```bash
python3 deploy/dev/fake-bitbucket.py /tmp/aduana-git
```

Create that bare repo with `http.receivepack` on and a Dockerfile on `main`. Then connect it on the Git page. Use your machine's network address in the URL, because the cluster must reach it too. Add an app from a repo using its clone URL, `http://<address>:7990/scm/demo/app.git`, and each push to `main` builds and deploys it.

## Wait for CI

A repo app can wait for CI before it builds: switch on Wait for CI in the New app dialog or in Settings → Source. Each new commit then waits until every check the Git server reports on it has passed. A failed check skips the commit, a newer commit replaces one still waiting, and a commit with no result after 2 hours is skipped. Build now doesn't wait.

aduana reads Bitbucket build statuses, and GitHub commit statuses and check runs (so GitHub Actions counts). The Git token needs read access to them: repo read on Bitbucket; on GitHub, `repo` for a classic token, or Commit statuses and Checks read access for a fine-grained one. Statuses are read every 15 seconds while a commit waits, and at once when a signed webhook arrives. To try it with the stand-in, post a status as CI would (see the top of `deploy/dev/fake-bitbucket.py`).

## Follow new image versions

Apps that run an image can turn on auto-deploy, in the New app dialog or in Settings → Source. The backend then lists the image's tags every 30 seconds, so it needs outbound HTTPS access to those registries. It signs in the same way pulls do (see below).

## Private registries

People with permission to manage registries add credentials on the Registries page: Docker Hub, GHCR, Amazon ECR, Google Artifact Registry, Azure, GitLab, Quay, Nexus, Harbor, Artifactory, or any registry that takes a username and password. Each one covers every image under its address, such as `nexus.example.com:8443` or `ghcr.io/acme`; when two match, the longer address wins.

Developers only type the image. When it matches a registry, aduana adds a pull secret to the app's namespace, the app's pods use it, and auto-deploy lists tags with it. The New app dialog shows which registry an image will pull with, never the credentials. Adding, editing or deleting a registry reaches running apps at once, without a deploy.

For ECR, enter an IAM access key. aduana exchanges it for registry tokens, which last 12 hours, and renews pull secrets every 6 hours. Images that no registry covers are pulled anonymously, except images on the cluster's build registry, which use its credentials as before.

## Security scanning

Every image an app runs is scanned for known vulnerabilities. The canvas flags apps whose deployed image has critical, high or medium findings, and the app panel's Security tab lists them. Scanning needs agent 0.5.0 or later; clusters with older agents just aren't scanned.

- **Images built from a repo** are scanned by a last step of the build Job, right after the push. The scan never holds up the deploy.
- **Every other deployed image**, including image apps, is scanned once per digest on the app's cluster, by a Job in `aduana-builds` that pulls with the same credentials as the app. An image counts once the agent has pinned it to a digest, at its first deploy.
- **Matching:** clusters only list each image's packages, as a CycloneDX SBOM. The backend matches the SBOMs against Trivy's vulnerability database with its own `trivy` binary, which the Compose image includes, and matches deployed images again every 6 hours, so new CVEs show up without pulling anything. A failed scan is retried after 6 hours.

- **Secrets:** scans also look for secrets left in an image's files, such as keys and tokens, with Trivy's secret scanner. Only the rule, file and line leave the cluster, never the secret itself. This needs agent 0.6.0 or later.

### Security gate

Each environment has a security gate, on by default. With it on, an image that is new to an app is scanned before it deploys there, and refused when the scan finds open vulnerabilities at or above a severity (critical by default) or secrets in its files.

- **A person's deploy** of an image that isn't scanned yet is refused with a message, and the image is queued for a scan on the app's cluster. Deploy again once the scan finishes. The same check runs when a deploy is requested for approval, and when it's approved.
- **A repo build** is held after it succeeds, until its own scan is checked, and then deploys by itself, or is refused. The Builds tab shows why. A build whose scan never comes is given up after 2 hours.
- **Auto-deploy** leaves a new tag the gate holds or refuses as a pending change.
- **Rollbacks and restarts** aren't checked: they're the way out of a bad deploy. Changing only settings, without a new image, isn't checked either.
- **Tags** are looked up in their registry, so the backend needs to reach the registry, as auto-deploy does.

Anyone who can see an environment can read its gate, from the environment settings. Changing it needs the `environment:security` permission. Without scanning on the platform (`ADUANA_SCANNING=off`) no gate applies. Blocking secrets needs agent 0.6.0 or later on the app's cluster; with an older agent such deploys are refused until it's updated.

The backend's Trivy must be the same version as the scanner image, or newer: an older Trivy can't read the SBOMs a newer one writes. After changing the version, rebuild the backend image with `docker compose up -d --build backend`; `make watch` doesn't rebuild it for `Dockerfile.dev` changes. If you run the backend on your machine, install Trivy, or set `ADUANA_TRIVY_PATH`. Compose runs a Trivy server (`trivy` service, `127.0.0.1:4954`) that keeps the database, and the backend matches against it with `ADUANA_TRIVY_SERVER`. Its first start downloads the database, so the backend waits for it once. Change its image tag together with `Dockerfile.dev`. A backend on your machine can use it too: `docker compose up -d trivy`, then set `ADUANA_TRIVY_SERVER=http://127.0.0.1:4954` and `ADUANA_TRIVY_SERVER_TOKEN=trivy_dev`. Without a server, the backend's Trivy downloads the database itself on the first match, so it needs outbound HTTPS access to `ghcr.io`, or a mirror in `ADUANA_TRIVY_DB_REPOSITORY`.

| Setting | Default |
| --- | --- |
| `ADUANA_SCANNING` | On. Set `off` to stop scanning |
| `ADUANA_TRIVY_IMAGE` | `aquasec/trivy:0.76.2`, the scanner image clusters use |
| `ADUANA_TRIVY_PATH` | `trivy`, the backend's binary |
| `ADUANA_TRIVY_CACHE_DIR` | A temporary folder; Compose keeps it in a volume |
| `ADUANA_SCAN_STORAGE_REQUEST`, `ADUANA_SCAN_STORAGE_LIMIT` | `2Gi` and `10Gi` of ephemeral storage for each scan |

## Upgrade an agent

Run `make agent-image`. On the Clusters page, click Update agent and apply the file. It holds no token, so the agent keeps its identity, and running apps aren't affected.

## Use Vault for secrets

Choose this before anyone saves a secret. Moving between stores isn't supported yet. Set these in `.env`:

| Setting | Value |
| --- | --- |
| `ADUANA_SECRET_STORE` | `vault` |
| `ADUANA_VAULT_ADDR` | Your Vault URL |
| `ADUANA_VAULT_MOUNT` | KV v2 mount, `secret` by default |
| `ADUANA_VAULT_AUTH` | `kubernetes` or `approle` |
| `ADUANA_VAULT_ROLE` | The Kubernetes role, or the AppRole role ID |
| `ADUANA_VAULT_SECRET_ID` | The AppRole secret ID |

This covers app secrets. Git tokens and registry passwords stay encrypted in Postgres.

## Deploy

CI (`.github/workflows/ci.yml`) tests every pull request. Pushes to `master` and `v*` tags publish `aduana-backend`, `aduana-web` and `aduana-agent` to `ghcr.io/<owner>`, where `<owner>` is the account or organization of the repository CI runs in, for amd64 and arm64. A `v1.2.3` tag also publishes the Helm chart to `oci://ghcr.io/<owner>/charts/aduana` at version `1.2.3`, and a GitHub release with the chart attached.

```bash
git tag v0.1.0 && git push origin v0.1.0
```

The chart lives in `charts/aduana`. See the docs' Install with Helm page.

## Layout

| Path | Contents |
| --- | --- |
| `backend/` | Go API: `internal/api` routes and agent gateway, `internal/render` manifests, `internal/audit`, `internal/authz`, `internal/store` (generated by sqlc) |
| `agent/` | aduana-agent: `internal/bundle` verification, `internal/apply` rules, `internal/status`, `internal/identity` |
| `proto/` | The agent protocol; run `make generate` after changing it |
| `backend/migrations/` | goose migrations, run at startup as the owner role |
| `backend/queries/` | SQL for sqlc; run `make generate` after changing it |
| `frontend/` | React, Vite, shadcn |
| `deploy/dev/` | Dex, Postgres, and local cluster setup for development |
| `deploy/web/` | The production web image: nginx with the UI and docs |
| `charts/aduana/` | The Helm chart |

## Tests

```bash
make test
```

The agent's tests cover what it must refuse: forged or replayed bundles, kinds outside its allow-list, and namespaces it doesn't own.

Backend tests create a private database per test, migrate it as `aduana_owner`, and connect as `aduana_app`, as production does.

Two tests guard the rules every new route must follow. `TestEveryRouteIsProtected` fails the build if a route declares no access rule. `TestEveryMutatingRouteIsAudited` fails it if a state-changing handler never reaches the audit recorder.
