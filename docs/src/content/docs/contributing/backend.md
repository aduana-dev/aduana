---
title: Backend
description: How to add an API route, a permission, a migration or a query to the Go backend.
sidebar:
  order: 3
---

The backend is one Go binary, `backend/cmd/aduana-backend`, built on chi and pgx. It serves `/healthz`, `/api/v1/*` and, with MCP on, `/mcp` and the OAuth discovery documents under `/.well-known/`. All request handling lives in `backend/internal/api`.

## Add a route

Every route is one row of the table in `Routes()`, in `backend/internal/api/server.go`. Nothing reaches a handler except through `guard`, which applies the row's access rule.

Each row must set `Access`:

| Access | Who gets through |
| --- | --- |
| `accessPublic` | Anyone. No session |
| `accessSelf` | Any session, such as `/auth/me` and `/auth/logout`. The handler itself limits results to what the caller may see |
| `accessPerm` | A session holding `Perm` |
| `accessProject` | A session that can see the project in `Project` |

A path with `{projectID}` must also set `Project: "projectID"`. The permission is then checked inside that project. When the path also has `{environmentID}`, a permission limited to some environments must cover that one. Someone who can't see the project gets a 404, not a 403, so project IDs don't leak.

These rows from the table show the pattern:

```go
{Method: "DELETE", Path: "/network-destinations/{destinationID}", Access: accessPerm, Perm: authz.NetworkDestinations, Handler: s.deleteDestination},
{Method: "DELETE", Path: envPath, Access: accessPerm, Perm: authz.EnvironmentManage, Project: "projectID", Handler: s.deleteEnvironment},
{Method: "GET", Path: envPath + "/apps", Access: accessPerm, Perm: authz.AppRead, Project: "projectID", Handler: s.listApps},
```

`envPath` is `/projects/{projectID}/environments/{environmentID}` and `appPath` adds `/apps/{appID}`.

`guard` also does these for every non-public route, so handlers don't repeat them:

- A mutating request with a body must be `application/json`, or it gets 415.
- A mutating request must carry `X-CSRF-Token`. The frontend's API client sends it.
- A denied request is written to the audit log as `access.denied`.

### Write the change through the audit recorder

Every handler for a non-GET route must call `s.audit.Mutate(...)` or `s.audit.Record(...)` in its own body. A helper that calls them for you doesn't count; the test reads each handler's source.

`Mutate` runs your function and writes the audit record in one transaction, so a change can't succeed without its record. If the function fails, the change rolls back and a failed record is written on its own. Here is `deleteDestination` from `backend/internal/api/network.go`:

```go
func (s *Server) deleteDestination(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "destinationID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "network_destination.delete", TargetType: "network_destination", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		d, err := q.GetNetworkDestination(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": d.Name}
		users, err := q.AppsUsingNetworkDestination(ctx, id.String())
		if err != nil {
			return err
		}
		if len(users) > 0 {
			// names lists each app as project/environment/app
			return conflict(fmt.Sprintf("%s is still used by %s. Remove it from their network rules and deploy first", d.Name, strings.Join(names, ", ")))
		}
		return q.DeleteNetworkDestination(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

Points to follow:

- Use the `q` passed to the function, not `s.q`. Only `q` is inside the transaction.
- The function may edit `ev`, for example to set `TargetID` once a row has an ID, or to add `Changes`.
- Set `ProjectID` on events inside a project, so the project's activity feed shows them.
- `Changes` must never hold a secret value.
- Return `audit.ErrNoChange` when there's nothing left to do, such as work another process already did. The transaction rolls back and nothing is recorded.
- Use `Record` only for events with no state change to pair with, such as viewing logs.

### Return errors people can read

Return `badRequest(msg)`, `conflict(msg)` or `forbidden(msg)` from inside `Mutate`, and pass any error to `s.fail`. It writes `{"error": {"code", "message"}}`. It also maps `pgx.ErrNoRows` to 404, a unique violation to 409 "that name is already taken", and a foreign-key violation to 409. Anything else is logged and returned as a 500 "something went wrong".

Write messages as plain sentences that say what to do next, as the existing ones do: `delete this environment's apps first`.

### Add a permission

Permissions live in `backend/internal/authz/authz.go`. Add a constant and a row to `Catalog`, with its scope (`ScopeGlobal` or `ScopeProject`), whether it can be limited to environments, and a description. The description is what a 403 shows: `authz.Denied` writes `you don't have permission to do this: it needs "<description>" (<name>)`.

A new project permission must also go in the `projectPermissions` set in `frontend/src/lib/auth.ts`, or the UI never shows what it unlocks.

A new global permission is held by Admin at once, but not by the seeded Platform role. Add it in a migration, as `00044_domains.sql` does for `domain:manage`:

```sql
UPDATE roles SET permissions = array_append(permissions, 'domain:manage')
WHERE name = 'platform' AND NOT 'domain:manage' = ANY (permissions);
```

### Tests that guard the table

`backend/internal/api/routes_test.go` fails the build when:

- a route declares no access rule (`TestEveryRouteIsProtected`)
- an `accessPerm` route names a permission that isn't in the catalog
- a route has no handler
- a path takes `{projectID}` but doesn't set `Project`
- a non-GET handler, or the OIDC callback, never calls `s.audit.Mutate` or `s.audit.Record` (`TestEveryMutatingRouteIsAudited`)

- a route marked for MCP breaks the rules in the next section (`TestMCPRoutes`)

These run without a database.

## Make a route reachable from MCP

MCP tools live in `backend/internal/mcpsrv`. They never touch the database: each calls REST routes in-process through `dispatch` (`backend/internal/api/mcp.go`), as the person who allowed the client, so `guard`, `permitted` and the audit run exactly as for the web app. A route is reachable this way only when its `Route` sets `MCP: mcpRead` (any connection) or `MCP: mcpWrite` (connections allowed to make changes).

To add a tool:

1. Write it in `mcpsrv` with `define(...)`, listing every route it calls as `"METHOD /path"`, the same pattern as in `Routes()`. Take project, environment and app names, not IDs, and return a trimmed view written for a model to read.
2. Mark those routes in `Routes()`, and add them to `mcpRoutes` in `routes_test.go`.
3. Add a test in `mcp_test.go` that calls the tool through a real MCP session (`e.mcpSession(c.mcpConnect("write").access)`).

`TestMCPRoutes` fails when a marked route is public, under `/auth`, `/oauth`, `/agent` or `/git`, behind a role permission other than those in `mcpRolePermissions`, or one of the routes that can't be undone (deleting or restoring an app). It also fails when a read route is not a GET, when a tool calls a route that isn't marked, or when a marked route has no tool. Name tools and write their descriptions with the words people use: Claude Code finds MCP tools by searching them.

## Add a migration

Migrations are goose SQL files in `backend/migrations`, named `000NN_name.sql`. A new one takes the number after the highest there. They're embedded in the binary (`backend/migrations/embed.go`) and run at startup as `aduana_owner`, through `ADUANA_MIGRATE_DATABASE_URL`.

```sql
-- +goose Up

-- A production cluster runs only the environment called prod, and prod runs only on a
-- production cluster. The API keeps the two in step; rows from before are left as they are.
ALTER TABLE clusters ADD COLUMN production boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE clusters DROP COLUMN production;
```

Requests run as `aduana_app`, which doesn't own the tables. A new table needs a grant in the same migration, or every query on it fails:

```sql
GRANT SELECT, INSERT, UPDATE, DELETE ON pr_environment_rules, pr_environments TO aduana_app;
```

Audit tables are the exception: `aduana_app` gets only `SELECT` and `INSERT` on them, so history can't be changed.

Write a `Down` section. Explain in a comment why the change exists, not what the SQL does. Under `make watch`, saving a migration restarts the backend, which applies it.

## Add a query

Queries are plain SQL in `backend/queries/*.sql`, one file per area, with sqlc annotations:

```sql
-- name: DeleteNetworkDestination :exec
DELETE FROM network_destinations WHERE id = $1;
```

Then regenerate:

```bash
make generate
```

This runs sqlc v1.31.1, which reads the schema from `backend/migrations` and writes Go to `backend/internal/store`. Don't edit `store` by hand. `backend/sqlc.yaml` sets pgx/v5, camelCase JSON tags, pointers for nullable columns, `uuid.UUID` for UUIDs and `time.Time` for timestamps.

`make generate` also runs buf for the agent protocol. See [Agent and protocol](/docs/contributing/agent-and-protocol/).

## Background loops

The backend runs its own loops for builds, scans, rollouts, webhooks, auto-deploy, registry refresh and PR environments. `main.go` starts them through `srv.Run(ctx)`. Several replicas can run at once: agent events pass between them through Postgres `LISTEN`/`NOTIFY` (`backend/internal/api/hub.go`). Live logs are forwarded: `agent_owners` records which replica holds each agent, and `backend/internal/api/peer.go` streams from it to the viewer's replica.

Loops record their changes in the audit log too, with the `audit.System` actor instead of a user.

Wrap a loop's round in `s.tick(ctx, "name", …)`. It times the round and counts it as failed when anything in it logged an error with the round's context.

## Logs, traces and metrics

The backend reports on itself through `obs/`, the module it shares with the agent. `obs.Setup` runs first in `main.go`. Without an OTLP endpoint every tracer and instrument is a no-op. [Monitor aduana itself](/docs/operator/deployment/monitoring/) is the operator's view, and the list of what exists. Keep it in step with the code.

- **Log with the context.** Use `slog.InfoContext(ctx, …)`, not `slog.Info(…)`, and `r.Context()` in a handler. The context is where a line gets its `request_id` and `trace_id`, and how a worker's round knows it failed.
- **A request is traced by the middleware** in `requestContext`. The span is named by the route's pattern. Queries become spans by themselves, named by their sqlc name.
- **A unit of background work gets a span from `s.work`**: sending a build, delivering a webhook. Use `s.step` for work that requests and polling both do: it makes a span only inside a trace, so polling makes none.
- **Outbound HTTP goes through `outbound.Transport`** (`backend/internal/outbound`), which times the call and records its host, never its path.
- **Changes are counted by the audit recorder**, as `aduana.audit.events` by action and outcome. A new action needs no new metric. Add an instrument in `observe.go` only for what the audit log can't say, such as a duration.
- **Keep secrets out.** No query strings, headers, bodies, query arguments or outbound paths in a span, a metric or a log line. Attributes of a metric must come from a short, fixed list: never an ID or anything a person typed.
- **Work that waits in a queue loses its trace** unless you carry it. Builds keep theirs in `builds.trace_context` (`keepBuildTrace`), and messages to and from agents carry a `traceparent`.

Tests read what was traced and measured with `captureTelemetry(t)`, called before `newEnv`. See `observe_test.go`.
