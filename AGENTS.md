# AGENTS.md

Instructions for coding agents working in this repository. Read [HANDOFF.md](HANDOFF.md) for the product context, decisions and stack, and [README.md](README.md) for running the stack locally.

## Layout

| Directory | What | Toolchain |
| --- | --- | --- |
| `backend/` | API server: Go, chi, pgx/v5, sqlc, goose migrations | Go 1.27 |
| `agent/` | In-cluster agent that connects out to the backend | Go 1.27 |
| `proto/` | Agent protocol (protobuf, buf) | buf |
| `frontend/` | UI: React, Vite, TypeScript | Node 26, pnpm 12 |
| `docs/` | Docs site: Astro Starlight | Node 26, pnpm 12 |
| `charts/aduana/` | Helm chart | helm |
| `deploy/` | Local dev setup and the web image's Dockerfile | Docker |

## Rules

- **Never touch the Compose database's data.** It holds the user's real data. Don't run `docker compose down -v`, don't remove the `pgdata` volume, and don't sign in to the running stack from scripts. Use a separate database for checks and drop it afterwards.
- After changing `backend/queries/*.sql` or `proto/`, run `make generate` and commit the generated code.
- Migrations are append-only. Add a new numbered file in `backend/migrations/`; never edit one that has been committed.
- **Use distroless runtime images** (`gcr.io/distroless/static:nonroot` for static Go binaries) whenever the process needs no shell, package manager or other OS tools. The backend and agent images are distroless. The web image stays on `nginx-unprivileged` Alpine because no distroless nginx image exists and its entrypoint fills in the config template with a shell script. Reach for Alpine only for a runtime image that needs those tools, and say why in a comment in the Dockerfile.
- **Build on Debian-based images** (`golang:1.27`, `node:26-slim`), not Alpine, in build stages and in the `Dockerfile.dev` images. Compiling on Alpine's musl is slower. The build stage never ships, so its size doesn't matter.
- Every mutation goes through `audit.Recorder.Mutate` (`backend/internal/audit/audit.go`), so the audit entry is written in the same transaction as the change.
- **Don't show implementation details in user-facing errors.** Developers using aduana shouldn't learn how it's built: no Kubernetes terms (kubelet, pods, install manifests, `kubectl`, RBAC, namespaces), no internal component names, and no raw errors from dependencies. Say what the person can't do, in plain words, such as "Metrics can't be shown right now." Log the real cause where operators can read it: `slog` in the backend, with the IDs needed to trace it, and `console.error` in the frontend. Operator-only screens and docs (Clusters, the operator guides) may name the underlying pieces.

## Before you push

CI (`.github/workflows/ci.yml`) runs everything below on every pull request and push to `master`. Run the same checks locally so a push doesn't fail there.

### 1. Tests and builds

Start Postgres first with `make deps`. The Go tests create and drop their own databases, so this is safe. Without `ADUANA_TEST_ADMIN_URL` the database tests are skipped rather than failing, so set it.

```bash
make test
```

That runs the backend and agent tests and builds the frontend and docs. CI also runs `go vet` and lints the Helm chart, which `make test` doesn't:

```bash
(cd backend && go vet ./...)
(cd agent && go vet ./...)
for f in charts/aduana/ci/*.yaml; do
  helm lint --strict charts/aduana -f "$f" && helm template aduana charts/aduana -f "$f" > /dev/null
done
```

### 2. Security scan

CI builds each image (`aduana-backend`, `aduana-web`, `aduana-agent`) and fails if Trivy finds a HIGH or CRITICAL vulnerability that has a fix. No image is published until all three pass. Run the same scan locally:

```bash
make scan
```

It needs Docker and Trivy (`brew install trivy`), builds each image for `linux/amd64`, and stops at the first image that fails. Run it whenever you change a Dockerfile, a base image, `go.mod`/`go.sum`, or anything the images copy in. Also run it before a release tag, even without changes: new CVEs are published against unchanged images all the time.

Keep Trivy current. CI uses v0.77.0; an older local Trivy, or a stale vulnerability database, can pass a scan that CI fails.

When the scan fails, fix the cause rather than hiding it:

- **OS packages:** bump the base image tag, or rebuild to pick up the latest digest of a distroless tag. The web image is on Alpine and runs `apk upgrade`, so a rebuild picks up fixes that Alpine has shipped but the nginx tag doesn't include yet.
- **Go modules** (reported as `gobinary`): upgrade the module with `go get <module>@<fixed version>`, then `go mod tidy`, in `backend/` or `agent/`.
- **The Go toolchain** (`stdlib`): bump the `golang:` image in the Dockerfiles and the `go` line in `go.mod`.
- **The Trivy binary** in the backend image: bump `aquasec/trivy` in `backend/Dockerfile`.

Suppress a finding in a `.trivyignore` file at the repo root only when it doesn't affect aduana and there is no fix to take. Give the reason in a comment next to the ID, and tell the user.

## Commits

Use Conventional Commits with a scope where one fits: `feat(scanning): …`, `fix: …`, `ci: …`, `docs: …`, `refactor(secrets): …`. Write the subject in the imperative and in lower case.
