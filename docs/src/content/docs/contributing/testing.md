---
title: Testing
description: What make test runs, how backend tests get a real database, the weekly check of buildpack builds, and what each kind of test is for.
sidebar:
  order: 6
---

## Run everything

Start Postgres first, with `make watch` or `make deps`. Then:

```bash
make test
```

This runs, in order:

1. The tests of `obs`, `cd obs && go test ./...`.
2. Backend tests, with `ADUANA_TEST_ADMIN_URL=postgres://postgres:postgres_dev@127.0.0.1:5432/postgres`.
3. Agent tests, `cd agent && go test ./...`.
4. The frontend's unit tests, `cd frontend && pnpm test`.
5. The frontend build, `cd frontend && pnpm build`, which type-checks with `tsc -b`.
6. The docs build, `cd docs && pnpm build`.

It doesn't run `pnpm lint`. Run that in `frontend/` yourself. It doesn't test the Helm chart either: run `make chart`.

:::caution
Without `ADUANA_TEST_ADMIN_URL`, every backend test that needs a database calls `t.Skip`. `go test ./...` then passes having tested almost nothing. Use `make test`, or set the variable when you run `go test` yourself:

```bash
cd backend
ADUANA_TEST_ADMIN_URL=postgres://postgres:postgres_dev@127.0.0.1:5432/postgres go test ./internal/api -run TestProductionClusters
```
:::

## Measure coverage

Start the databases with `make deps`, then:

```bash
make cover
```

This runs the backend and agent tests and prints the share of statements they reach in each. Generated code, such as the sqlc queries, isn't counted. To see which lines the tests miss, open `backend/coverage/index.html` or `agent/coverage/index.html`. To measure one of them, run `make cover-backend` or `make cover-agent`.

CI reports the same numbers in the summary of each run. There is no minimum, so low coverage doesn't fail a build.

## Backend tests

Most backend tests are in `backend/internal/api` and drive the real HTTP handler. `newEnv(t)` in `backend/internal/api/harness_test.go` sets each test up as production runs:

- It connects as the Postgres superuser from `ADUANA_TEST_ADMIN_URL` and creates a private database `aduana_test_<hex>`, owned by `aduana_owner`.
- It runs every migration as `aduana_owner`.
- It serves requests through `aduana_app`, so a missing grant fails the test.
- It starts an `httptest` server with the full route table and a random master key.
- It drops the database when the test ends.

`newEnv` takes optional functions that change the config, for tests that need a setting such as OIDC or scanning.

`e.client()` is a browser: it keeps cookies and sends the CSRF token. `e.signInAdmin()` creates an Admin user in the database, as if they had signed in through the IdP, and returns a client with their session. `e.signIn(email, role)` does the same for any user and role. To test the OIDC flow itself, `newIdP` and `withIdP` run a fake OIDC provider. The test server maps the groups `admins` to Admin, `sre` to Platform and `everyone` to User. `c.do(method, path, body)` returns the response, and `c.must(status, ...)` fails the test on any other status.

Helpers for common setup live next to the tests that introduced them: `e.setupCluster` and `e.createApp` in `agent_test.go` (with a fake agent), `e.addUser` and `e.addTeam` in `access_test.go`, `e.setupBuilds` in `builds_test.go`. Reuse them before writing new ones.

A typical test reads as a story of requests and expected statuses. From `placement_test.go`:

```go
func TestClusterEnvironmentLimits(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin) // dev, running staging
	envs := "/projects/" + c.Project.ID.String() + "/environments"

	// By default a cluster runs every environment but prod.
	admin.must(201, "POST", envs, createEnvironmentRequest{Name: "qa", ClusterID: c.ID})
	if r := admin.do("POST", envs, createEnvironmentRequest{Name: "prod", ClusterID: c.ID}); r.Status != 400 {
		t.Fatalf("prod on a cluster that doesn't name it: %d %s", r.Status, r.Body)
	}
	// ...
}
```

### Tests without a database

Some tests run without Postgres and always run:

- `routes_test.go` checks the route table: every route declares access, and every mutating handler calls the audit recorder. See [Backend](/docs/contributing/backend/#tests-that-guard-the-table).
- `backend/internal/render` tests check the manifests aduana produces.
- `backend/internal/scan` tests read Trivy output from fixtures in `backend/internal/scan/testdata`.

### What to test

- A new route: the happy path, the 403 for someone without the permission, and the 404 for someone who can't see the project.
- A new state change: that it's audited, with `c.audit(query)`, and that `Changes` holds no secret.
- Anything gated on an agent version: an old agent is refused with its message.

## Agent tests

```bash
cd agent && go test ./...
```

They need no cluster; they use fake Kubernetes clients and fixtures such as `agent/internal/build/testdata/scan-alpine-3.18.0.log`. They prove what the agent refuses: forged or replayed bundles, kinds outside the allow-list, and namespaces it doesn't own. [Agent and protocol](/docs/contributing/agent-and-protocol/#what-agent-tests-must-cover) lists what a change must cover.

## Sample apps for buildpacks

```bash
make check-buildpacks          # every sample app
make check-buildpacks APP=go   # one of them
```

[Building without a Dockerfile](/docs/operator/architecture/builds-and-scanning/#buildpacks) uses public images that change without aduana changing. This check finds out when they stop working together. It takes the images aduana uses by default, as they are today, and does this for each app in `deploy/ci/buildpacks/apps`, at least one per language:

1. Builds the app on the previous version of the base image, with the agent's own code.
2. Runs it with the limits aduana puts on every app, and calls it.
3. Moves it to the current base image, and checks that only the base image changed.
4. Runs and calls it again.

It creates a cluster with kind and deletes it at the end, and your `kubectl` context stays as it is. It needs Docker, Go, Git and about 15 GB of disk, and downloads several gigabytes. The test is `TestSampleApps` in `agent/internal/build`; `go test ./...` skips it.

The `Buildpacks` workflow (`.github/workflows/buildpacks.yml`) runs it every Monday on Intel and ARM machines, and on pull requests that change how the agent builds. You can also start it from the **Actions** tab. It isn't part of the `ci` result, because an outage of a public registry fails it too.

**When the weekly run fails,** run it again first, in case a download failed. If it fails again, the log names the app and the step that broke. Until there's a fix, operators can pin the last version that worked, with the settings under [Building without a Dockerfile](/docs/operator/configuration/#building-without-a-dockerfile). The log of the last run that passed starts with the exact versions it used.

GitHub emails a failed run to the person who last changed the workflow's schedule. In a public repository, it turns the schedule off after 60 days without any activity.

## Helm chart tests

```bash
make chart
```

This needs `helm`, and no cluster. It runs `deploy/ci/chart.sh`, as CI does, which:

1. Lints and renders the chart with each values file in `charts/aduana/ci`, and checks that it takes no secret values.
2. Runs the suites in `charts/aduana/tests` with [helm-unittest](https://github.com/helm-unittest/helm-unittest). The first run downloads it to `bin/`, at a pinned version and checksum.

Linting shows that the chart renders. The suites check what it renders: an upgrade never deletes the master key, network policies let in only who they should, pods run without root, a missing required setting stops the install, and each component is told the right address of the others. When you change a template or a default, add a test for what must stay true.

## Capacity benchmark

```bash
make bench
```

This measures how many people one backend serves at once, and what gives out first. It needs Docker and `go`, takes about 30 minutes, and isn't part of `make test` or CI. The numbers it found are on the [Sizing](/docs/operator/deployment/sizing/) page.

`deploy/bench/run.sh` starts the real backend image and a Postgres of its own, each in a container with a CPU and memory limit, and removes both when the run ends. It uses its own container names and ports and no named volume, so it never touches the Compose stack. The program, `backend/cmd/aduana-bench`, refuses to start against any other backend or database.

What a run does:

1. **Fills the database.** People, teams and sessions are written straight to Postgres. Clusters, projects, environments and apps are created through the API, and every environment is deployed.
2. **Stands in for the agents.** One per cluster, over the real protocol: the signed handshake, bundle fetches, apply results, status every 2 seconds for workloads that changed, usage for every workload every 15 seconds, live logs, and answers to telemetry queries.
3. **Adds people in steps:** 50, 100, 200 and so on. In each step they open the app at 10 a second, and the step is measured for two minutes once all of them are in. Each one does what the web app does with a page open, on the web app's own timers. One in ten also has a Claude Code connection. `backend/internal/bench/mix.go` is the whole model.
4. **Stops at the first step that breaks a limit,** then closes in between that step and the last one that passed.

The report is written to `bench-results/`, as Markdown and JSON, with the backend's log of the run next to it as `backend.log`.

| Setting | What it changes | Default |
| --- | --- | --- |
| `BENCH_BACKEND_CPUS` | The backend's CPU limit | `1` |
| `BENCH_BACKEND_MEMORY_MIB` | The backend's memory limit | `1024`, the chart's limit |
| `BENCH_PG_CPUS`, `BENCH_PG_MEMORY_MIB` | Postgres's limits | `2`, `2048` |

`BENCH_ARGS` goes to the program. `--clusters`, `--projects`, `--environments` and `--apps` set the fleet, and `--only 200` runs one step with 200 people instead of searching:

```bash
make bench BENCH_ARGS="--only 200"
```

Run it on a quiet machine. The program that simulates the people runs on your machine, outside the containers' limits. When it falls behind its own schedule, the report says that the machine was the limit, and that step tells you nothing about aduana.

`make bench-smoke` runs a small fleet and one 30-second step. It checks the benchmark itself, after a change to the API or the agent protocol.

**When you change what the web app polls,** change `mix.go` to match. Each line there names the frontend file its interval comes from.

## Frontend and docs

Frontend unit tests run with Vitest and sit next to the code they test, as `*.test.ts`. They cover logic in `frontend/src/lib`, such as the remembered Observability filters, not components. `pnpm build` catches type errors, and `pnpm lint` catches hook mistakes. Check UI changes by hand in the running app.

The docs build fails on broken frontmatter or MDX. It doesn't check links.
