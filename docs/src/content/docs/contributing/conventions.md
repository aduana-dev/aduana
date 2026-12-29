---
title: Conventions
description: Branches, commit messages, and the rules that keep the code, the database and the copy consistent.
sidebar:
  order: 8
---

## Branches

- The default branch is `master`.
- Work on a branch named for the feature: `feat/<name>`, such as `feat/pr-environments` or `feat/build-options`.

## Commit messages

The subject is lowercase, with a type prefix:

| Prefix | For |
| --- | --- |
| `feat:` | New behaviour |
| `fix:` | A bug fix |
| `ui:` | A change to the UI only |
| `chore:` | Anything that changes no behaviour |

Examples from the history:

```text
feat: production clusters and the prod environment
feat: canvas shows which public routes serve and which wait for approval
fix: security gates
```

The body describes the behaviour, as a user or operator would see it, not the code. Mention:

- the migration numbers the change adds, such as `00049`
- the agent version it needs, such as "needs agent 0.10.0"
- whether operators must re-apply the agent manifest, for new RBAC

## Code

- **Every route declares its access** and **every mutating handler calls the audit recorder.** Tests enforce both. See [Backend](/docs/contributing/backend/).
- **Access is checked from the URL, never from the request body.** Scope a project route with `Project: "projectID"`.
- **Changes and their audit records share a transaction**, through `audit.Mutate`. Never write an audit record for a change that might not commit.
- **Secret values never go into audit records, logs or API responses**. No API returns a secret value. The same holds for traces and metrics: see [Backend](/docs/contributing/backend/#logs-traces-and-metrics).
- **Log with the context**: `slog.ErrorContext(ctx, …)`. Lines are JSON, and the context gives them their request and trace.
- **Don't edit generated code.** `backend/internal/store` comes from sqlc and `proto/agent/v1/agent.pb.go` from buf. Run `make generate`.
- **Gate features on the agent version** when an older agent would do the wrong thing. See [Agent and protocol](/docs/contributing/agent-and-protocol/).
- **The agent refuses by default.** A new kind, namespace or message needs an explicit rule and a test for what it refuses.
- **Comments explain why**, in full sentences. The code shows what.

## Database

- goose never re-runs a migration it has applied. To change a shipped migration, add a new one.
- Grant new tables to `aduana_app` in the same migration.
- Never run `docker compose down -v` or delete the `pgdata` volume. It wipes your local database.

## Copy

- Plain, short sentences. "aduana" in lowercase.
- Sentence case for every label, button and title.
- Error messages say what happened and what to do: `delete this environment's apps first`, `volumes need the cluster agent at version 0.7.0 or later. Ask an admin to upgrade <cluster>`.
- A 403 names the permission it needs, through `authz.Denied`.
- Use the UI's terms everywhere, in code comments and docs too: Teams, External endpoints, Internal endpoint, Settings view.

## Docs

Update these docs in the same change as the behaviour. See [Documentation](/docs/contributing/documentation/) for the style rules.
