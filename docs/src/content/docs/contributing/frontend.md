---
title: Frontend
description: The React app's stack, how it talks to the API, and the rules for pages, permissions and UI copy.
sidebar:
  order: 5
---

The UI is a React single-page app in `frontend/`. It's built with Vite and served on the same origin as the API, because the session cookie must stay first-party.

## Stack

| Part | What we use |
| --- | --- |
| Runtime | Node 26, pnpm 12 |
| Language | TypeScript 7 (`typescript ~7.0.2`) |
| Build | Vite 8 |
| UI | React 19, shadcn on Radix, Tailwind 4, lucide icons |
| Data | TanStack Query 5 |
| Canvas | `@xyflow/react` |
| Charts | Recharts |
| Routing | React Router 7 |
| Lint | oxlint (`frontend/.oxlintrc.json`) |

Imports use the `@/` alias for `frontend/src`.

## Commands

```bash
cd frontend
pnpm dev     # Vite on :5173, proxying /api and /docs
pnpm build   # tsc -b, then vite build into frontend/dist
pnpm lint    # oxlint
```

`pnpm build` is the type check. There are no frontend unit tests, so `make test` runs `pnpm build` to catch type errors. oxlint treats `react/rules-of-hooks` as an error.

## Where things go

- `src/App.tsx` declares the routes.
- `src/pages/` has one file per page, such as `canvas.tsx` or `clusters.tsx`.
- `src/components/` has panels, dialogs and settings sections. `app-inspector.tsx` is the app panel, `changes.tsx` the Changes dialog, `app-shell.tsx` the sidebar.
- `src/components/ui/` has shadcn components. Add new ones with the shadcn CLI; `components.json` is set up.
- `src/lib/api.ts` is the API client and its response types.
- `src/lib/auth.ts` has `useMe()` and `can()`.

## Talk to the API

Use the client in `src/lib/api.ts`, never `fetch` directly:

```ts
const destinations = useQuery({
  queryKey: ["network-destinations"],
  queryFn: () => api.get<NetworkDestination[]>("/network-destinations"),
})
```

The client prefixes `/api/v1`, sends JSON, and adds the `X-CSRF-Token` header to every non-GET request. The token comes from `/auth/me`, which `useMe()` loads. A failed request throws `ApiError` with the HTTP `status`, the backend's error `code` and its `message`. Show `message` to the user: the backend writes it for people.

A deploy the security gate holds while a scan runs comes back with `code` `security_gate`, plus `reason` and `appId`. The canvas uses them to point at the app.

After a mutation, invalidate the queries it affects instead of patching the cache by hand. The `QueryClient` in `src/main.tsx` turns off retries and refetch on window focus.

The canvas follows live changes through a server-sent event stream at `.../environments/{environmentID}/events`. Logs use another one at `.../apps/{appID}/logs`.

## Permissions in the UI

`can(me, permission, projectId?, environment?)` says whether to show something. Pages that need a global permission are only routed when the user holds it, and their sidebar entries have a matching `show`:

```tsx
{can(user, "cluster:read") && <Route path="/clusters" element={<ClustersPage me={user} />} />}
```

The UI hides what a user can't do; the backend enforces it. Never rely on the UI for access control.

When you add a project permission in `backend/internal/authz`, also add it to the `projectPermissions` set in `src/lib/auth.ts`. Otherwise `can()` looks for it among the user's role permissions and always says no.

## UI copy

- Write plain, short sentences. Say what something does for the user, not how Kubernetes does it.
- Use sentence case for labels, buttons and titles: **Add a domain**, **Require deploy approval**.
- Call things what the rest of the UI calls them: Teams, External endpoints, Internal endpoint, Environment settings.
- Most error text comes from the backend, so write it there with the same care.

## Theme

The theme is light or dark. `src/components/theme.ts` reads the saved choice from `localStorage` (`aduana-theme`), falls back to the system setting, and toggles the `dark` class on `<html>`. Colours are CSS variables in `src/index.css`.
