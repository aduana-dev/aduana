---
title: Documentation
description: How this docs site is built and served, how to add a page, and the style rules pages follow.
sidebar:
  order: 7
---

This site lives in `docs/`. It's an [Astro Starlight](https://starlight.astro.build/) site, and aduana serves it itself at `/docs`, on the same origin as the UI.

## Run it

| How you run aduana | How the docs run |
| --- | --- |
| `make watch` | The Compose `docs` service runs `astro dev`, and the frontend's Vite proxy serves it at http://localhost:5173/docs/ |
| On your machine | Run `pnpm install` in `docs/` once, then `make docs` next to `make frontend`. Astro listens on :4321 |

Vite proxies `/docs` to `ADUANA_DOCS_URL`, which defaults to `http://127.0.0.1:4321`. In Compose it's `http://docs:4321`. Astro's dev server links its own scripts and styles at root paths such as `/@vite/client` and `/node_modules/...`, which the UI's dev server also uses, so the proxy adds `/docs` to those paths in every docs page and script it passes on. The proxy passes WebSockets too, and Astro's hot reload listens at `/docs/__vite_hmr`, so hot reload works through it. In Compose the docs are built with the same placeholder site URL as the web image, and the proxy swaps it for the address you opened the docs at, so `llms.txt` and canonical links point at localhost or the tunnel, whichever you're on. The UI's sidebar links to the docs as **Documentation**.

Under `make watch`, saving a page hot-reloads it. Changing `astro.config.mjs`, `package.json` or the lockfile rebuilds the docs image.

## Build it

```bash
cd docs
pnpm build
```

This writes a static site to `docs/dist`. `make test` runs the same build, so a broken page fails it.

Every URL lives under the base path `/docs`, except on the [public site](#public-site). `ADUANA_DOCS_SITE` sets the absolute site URL at build time, for canonical links and `llms.txt`. It defaults to `http://localhost:5173`. Set it to the install's public URL, the same as `ADUANA_PUBLIC_URL`, when building for a real install:

```bash
ADUANA_DOCS_SITE=https://aduana.example.com pnpm build
```

In production, serve `docs/dist` at `/docs/` from the same reverse proxy that serves the UI. See [Frontend and docs](/docs/operator/deployment/frontend-and-docs/).

## Public site

The same docs are published at https://docs.aduana.dev. The `Docs` workflow (`.github/workflows/docs.yml`) builds them and deploys them to GitHub Pages on every push to `master` that changes `docs/`. You can also start it by hand from the **Actions** tab.

The public site follows `master`, so it can describe changes that aren't released yet. The docs each install serves at `/docs` match the version it runs.

The public site sits at the root of its domain, so the workflow builds with `ADUANA_DOCS_BASE=/`. Pages still link to each other as `/docs/...`, and `docs/src/rebase-links.mjs` rewrites those links in the built files. The build fails if it misses one, and CI runs this build on every pull request.

The dev server doesn't rewrite links, so preview the public site from a build:

```bash
cd docs
ADUANA_DOCS_BASE=/ pnpm build
ADUANA_DOCS_BASE=/ pnpm preview
```

## The quick install script

`docs/public/quick-install.sh` is served as it is, at https://docs.aduana.dev/quick-install.sh. Other sites link to that address, so don't move it. A change to it goes live with the next docs deploy, without a release. It must keep working with every release from its `MIN_VERSION`, on the `bash` 3.2 that macOS ships. Check it with `shellcheck`, then run an install, an upgrade from an older release (`--version 0.12.0`, then the script again) and an uninstall. See [Quick install](/docs/operator/deployment/quick-install/).

## How the site is set up

`docs/astro.config.mjs` holds the whole setup:

- **Theme.** The docs share the look of the [landing page](https://aduana.dev). `@catppuccin/starlight` sets the base colours, with Mocha in dark mode, Latte in light mode, and the Blue accent. `docs/src/styles/theme.css` adds the landing page's fonts, surfaces and buttons, and colours the diagrams. `docs/src/styles/home.css` styles the homepage.
- **Fonts.** Headings use Archivo, in the landing page's cut (`docs/src/assets/fonts/`). It has only ASCII and typographic punctuation, so other characters in a heading show in Geist. Text uses Geist, and code uses Geist Mono.
- **Homepage.** `Hero.astro` puts the logo above the headline, as on the landing page, so the top bar leaves it out there. `index.mdx` builds its map of the docs from the `Board` and `Section` components, and the quick install from `Install`. Pages listed there are picked by hand, so update them when you rename a page.
- **Sidebar.** One group per audience: Overview, User guides, Operator guides (with Prerequisites, Architecture, Deployment and Security), and Contributing. Each group lists its folder's pages automatically, so adding a page needs no config change. FAQ and Troubleshooting sit at the top level.
- **Edit links and dates.** Each page links to its source on GitHub, and shows when it was last changed, from Git history.
- **llms.txt.** `starlight-llms-txt` writes files for AI tools into `dist`:
  - `llms.txt`, an index of the site
  - `llms-full.txt`, every page in full
  - `llms-small.txt`, a shorter version
  - one file per custom set, in `_llms-txt/`: `user-guides.txt`, `operator-guides.txt` and `contributing.txt`

  Overview pages are promoted to the top of these files, and Contributing pages are demoted to the end.

## Add a page

Pages are Markdown in `docs/src/content/docs/<folder>/<slug>.md`. A page's URL is its path: `contributing/testing.md` is `/docs/contributing/testing/`.

Every page needs this frontmatter:

```md
---
title: Testing
description: What make test runs, and what each kind of test is for.
sidebar:
  order: 6
---
```

- `title` is the page heading and the sidebar label. Don't repeat it as a `#` heading in the body.
- `description` is one sentence. It's used for search results, link previews and `llms.txt`.
- `sidebar.order` sets the page's place within its folder. Lower comes first.

Use `.md` unless you need a component. Asides work in plain Markdown:

```md
:::caution
Never run `docker compose down -v`.
:::
```

The types are `note`, `tip`, `caution` and `danger`.

For components, name the file `.mdx` and import what you use:

```mdx
import { Steps, FileTree, Tabs, TabItem } from '@astrojs/starlight/components';
```

Wrap numbered procedures in `<Steps>`. In `.mdx`, curly braces in prose are JavaScript, so put text such as `${{ app.NAME }}` inside backticks or a code block.

Take UI screenshots in both themes, with sample data. Save them in `docs/src/assets/` as `name.png` and `name-dark.png`, at the same size, and show them with the `Screenshot` component, which picks the one that matches the reader's theme:

```mdx
import Screenshot from "../../../components/Screenshot.astro"

<Screenshot name="canvas/canvas-overview" alt="What the screenshot shows." />
```

Link to other pages with the base path and a trailing slash: `/docs/user-guide/canvas/`. The build doesn't check links, so follow each one you add.

## Style

- Write for the audience the section names: developers in User guides, platform operators in Operator guides, aduana engineers in Contributing.
- Use plain, short, declarative sentences. One idea per sentence.
- Write "aduana" in lowercase, always, even at the start of a sentence.
- Put UI labels in **bold**, exactly as the UI writes them, in sentence case: **Require deploy approval**, **Add a domain**.
- Put code, file paths, permissions and environment variables in backticks: `app:deploy`, `ADUANA_PUBLIC_URL`.
- Use the UI's words: Teams, not groups; External endpoints, not public routes.
- Ground every statement in the code. Don't describe a feature, flag or label you haven't found in the source. When something isn't supported, say so plainly.
- Quote error messages exactly, from the code.
- Name required agent versions, such as "needs agent 0.7.0 or later".
